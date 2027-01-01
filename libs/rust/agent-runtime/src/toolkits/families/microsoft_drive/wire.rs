//! One call to Microsoft Graph for a toolkit that works on files: the bearer,
//! the transport, the caps on an answer, and the one way a failure is named.
//!
//! A change is sent once: the transport follows no redirect and never repeats
//! a request, so a change whose answer was lost is an unknown outcome.

use std::fmt;
use std::sync::{Arc, OnceLock};
use std::time::Duration;

use adk_core::{AdkError, ErrorCategory, ErrorComponent, RetryHint};
use async_trait::async_trait;
use reqwest::header::{
    ACCEPT, AUTHORIZATION, CONTENT_LENGTH, CONTENT_TYPE, HeaderName, HeaderValue, LOCATION,
    USER_AGENT,
};
use reqwest::{Method, Request, StatusCode, Url};
use serde_json::{Map, Value};
use zeroize::Zeroizing;

use crate::egress::BuildForRun as _;
use crate::toolkits::mcp_error::McpErrorRedaction;

pub(in crate::toolkits::families) const GRAPH_BASE: &str = "https://graph.microsoft.com/v1.0/";
const SHAREPOINT_SUFFIX: &str = ".sharepoint.com";
const OTHER_TENANT: &str = "the file is kept by another organization; this toolkit exchanges files only with the organization of its own site or drive, so nothing was read or sent";
const CONNECT_TIMEOUT: Duration = Duration::from_secs(5);
const REQUEST_TIMEOUT: Duration = Duration::from_secs(30);
const POOL_IDLE_TIMEOUT: Duration = Duration::from_mins(1);
const MAX_IDLE_PER_HOST: usize = 4;
const MAX_RESPONSE_BYTES: usize = 2 * 1_024 * 1_024;
pub(in crate::toolkits::families) const MAX_OUTPUT_BYTES: usize = 512 * 1_024;
const USER_AGENT_VALUE: &str = "elitea-worker-rust/0.1";

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum DriveErrorCode {
    InvalidConfiguration,
    InvalidInput,
    Authentication,
    Authorization,
    NotFound,
    RateLimited,
    Timeout,
    DependencyUnavailable,
    InvalidResponse,
    ResourceExhausted,
    /// The request may have reached Graph, and the answer was lost.
    ConnectionLost,
    /// Graph refused a change because the target is in a conflicting state
    /// (a taken name, a locked file, a stale version).
    Conflict,
    /// A change was sent and Graph did not confirm it: it may or may not have
    /// been applied.
    OutcomeUnknown,
    /// A file this tool will not read; [`DriveError::detail`] says
    /// which of its fixed reasons.
    FileRefused,
}

pub(crate) struct DriveError {
    code: DriveErrorCode,
    /// A fixed sentence for the one cause behind `code` (never data from the
    /// provider or the arguments).
    detail: Option<&'static str>,
}

impl DriveError {
    #[must_use]
    pub(crate) const fn code(&self) -> DriveErrorCode {
        self.code
    }

    #[must_use]
    pub(crate) const fn retryable(&self) -> bool {
        matches!(
            self.code,
            DriveErrorCode::RateLimited
                | DriveErrorCode::Timeout
                | DriveErrorCode::DependencyUnavailable
                | DriveErrorCode::ConnectionLost
        )
    }

    /// This failure of a CHANGE: a request that may have reached Graph and
    /// got no answer (a timeout, a lost connection) leaves the outcome
    /// unknown, which is not a failure to retry.
    #[must_use]
    pub(crate) const fn for_effect(self) -> Self {
        match self.code {
            DriveErrorCode::Timeout | DriveErrorCode::ConnectionLost => outcome_unknown(),
            _ => self,
        }
    }

    pub(crate) fn into_adk(self) -> AdkError {
        let (category, code, message) = self.parts();
        let message = self.detail.unwrap_or(message);
        AdkError::new(ErrorComponent::Tool, category, code, message).with_retry(RetryHint {
            should_retry: self.retryable(),
            retry_after_ms: None,
            max_attempts: None,
        })
    }

    /// The same failure for a toolkit on the drive of a person: the sentences
    /// name `OneDrive`, and the category says the rest.
    pub(crate) fn into_onedrive_adk(self) -> AdkError {
        let mut error = self.into_adk();
        error.code = "onedrive.request.failed";
        error.message = error.message.replace("SharePoint", "OneDrive");
        error
    }

    const fn parts(&self) -> (ErrorCategory, &'static str, &'static str) {
        match self.code {
            DriveErrorCode::InvalidConfiguration => (
                ErrorCategory::InvalidInput,
                "sharepoint.configuration.invalid",
                "the SharePoint toolkit configuration is invalid",
            ),
            DriveErrorCode::InvalidInput => (
                ErrorCategory::InvalidInput,
                "sharepoint.request.invalid",
                "SharePoint rejected the request as invalid, for example a name or a value it does not accept",
            ),
            DriveErrorCode::Authentication => (
                ErrorCategory::Unauthorized,
                "sharepoint.authentication.failed",
                "SharePoint authentication failed",
            ),
            DriveErrorCode::Authorization => (
                ErrorCategory::Forbidden,
                "sharepoint.authorization.failed",
                "SharePoint did not authorize the request",
            ),
            DriveErrorCode::NotFound => (
                ErrorCategory::NotFound,
                "sharepoint.resource.not_found",
                "the requested SharePoint resource was not found",
            ),
            DriveErrorCode::RateLimited => (
                ErrorCategory::RateLimited,
                "sharepoint.rate_limited",
                "Microsoft Graph rate limited the SharePoint request",
            ),
            DriveErrorCode::Timeout => (
                ErrorCategory::Timeout,
                "sharepoint.timeout",
                "the SharePoint request timed out",
            ),
            DriveErrorCode::DependencyUnavailable => (
                ErrorCategory::Unavailable,
                "sharepoint.unavailable",
                "Microsoft Graph is unavailable",
            ),
            DriveErrorCode::InvalidResponse => (
                ErrorCategory::Internal,
                "sharepoint.response.invalid",
                "Microsoft Graph returned an invalid SharePoint response",
            ),
            DriveErrorCode::ResourceExhausted => (
                ErrorCategory::InvalidInput,
                "sharepoint.resource_exhausted",
                "the SharePoint request or response exceeds its approved limit",
            ),
            DriveErrorCode::ConnectionLost => (
                ErrorCategory::Unavailable,
                "sharepoint.connection_lost",
                "the connection to Microsoft Graph was lost before it answered",
            ),
            DriveErrorCode::Conflict => (
                ErrorCategory::InvalidInput,
                "sharepoint.conflict",
                "SharePoint refused the change because it conflicts with the current state of the target, for example a name that is already taken",
            ),
            DriveErrorCode::OutcomeUnknown => (
                ErrorCategory::Unavailable,
                "sharepoint.outcome_unknown",
                "SharePoint did not confirm the change: it may or may not have been applied, so check the target before repeating it",
            ),
            DriveErrorCode::FileRefused => (
                ErrorCategory::InvalidInput,
                "sharepoint.file.refused",
                "this tool does not read that file",
            ),
        }
    }

    #[cfg(test)]
    pub(in crate::toolkits) const fn fixture(code: DriveErrorCode) -> Self {
        Self { code, detail: None }
    }
}

impl fmt::Debug for DriveError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("DriveError")
            .field("code", &self.code)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for DriveError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self.code {
            DriveErrorCode::InvalidConfiguration => {
                "the SharePoint client configuration is invalid"
            }
            DriveErrorCode::InvalidInput => "the SharePoint request is invalid",
            DriveErrorCode::Authentication => "SharePoint authentication failed",
            DriveErrorCode::Authorization => "SharePoint authorization failed",
            DriveErrorCode::NotFound => "the SharePoint resource was not found",
            DriveErrorCode::RateLimited => "Microsoft Graph rate limited the SharePoint request",
            DriveErrorCode::Timeout => "the SharePoint request timed out",
            DriveErrorCode::DependencyUnavailable => "Microsoft Graph is unavailable",
            DriveErrorCode::InvalidResponse => {
                "Microsoft Graph returned an invalid SharePoint response"
            }
            DriveErrorCode::ResourceExhausted => {
                "the SharePoint request or response exceeds its approved limit"
            }
            DriveErrorCode::ConnectionLost => "the connection to Microsoft Graph was lost",
            DriveErrorCode::Conflict => "SharePoint reported a conflicting state",
            DriveErrorCode::OutcomeUnknown => "SharePoint did not confirm the change",
            DriveErrorCode::FileRefused => "the file is not read by this tool",
        })
    }
}

impl std::error::Error for DriveError {}

pub(in crate::toolkits) struct DriveHttpResponse {
    pub(in crate::toolkits) status: StatusCode,
    pub(in crate::toolkits) content_type: Option<Box<str>>,
    /// The `Location` of a redirect (a drive item's content is one).
    pub(in crate::toolkits) location: Option<Box<str>>,
    /// The answer was larger than the cap and its body was not buffered
    /// (`body` is empty). The status is still true: a caller that changed
    /// something reads it before it reads the size.
    pub(in crate::toolkits) oversize: bool,
    /// The status arrived and the body did not (a stalled or dropped
    /// connection): `Timeout` or `ConnectionLost`. The status is still true;
    /// what the caller makes of it depends on whether it changed anything.
    pub(in crate::toolkits) body_lost: Option<DriveErrorCode>,
    pub(in crate::toolkits) body: Vec<u8>,
}

#[async_trait]
pub(in crate::toolkits) trait DriveTransport: Send + Sync {
    /// One request, its answer bounded at [`MAX_RESPONSE_BYTES`].
    async fn execute(&self, request: Request) -> Result<DriveHttpResponse, DriveError>;

    /// One request whose answer may be as large as `max_body` bytes (a file's
    /// content). The real transport refuses a larger answer before it
    /// buffers it; a transport that cannot bound a stream checks afterwards.
    async fn execute_bounded(
        &self,
        request: Request,
        max_body: usize,
    ) -> Result<DriveHttpResponse, DriveError> {
        let mut response = self.execute(request).await?;
        if response.body.len() > max_body {
            response.body = Vec::new();
            response.oversize = true;
        }
        Ok(response)
    }
}

struct ReqwestDriveTransport {
    http: crate::egress::HttpClient,
}

#[async_trait]
impl DriveTransport for ReqwestDriveTransport {
    async fn execute(&self, request: Request) -> Result<DriveHttpResponse, DriveError> {
        self.execute_bounded(request, MAX_RESPONSE_BYTES).await
    }

    async fn execute_bounded(
        &self,
        request: Request,
        max_body: usize,
    ) -> Result<DriveHttpResponse, DriveError> {
        let mut response = self
            .http
            .execute(request)
            .await
            .map_err(|error| map_reqwest_error(&error))?;
        let declared_oversize = response
            .headers()
            .get(CONTENT_LENGTH)
            .and_then(|value| value.to_str().ok())
            .and_then(|value| value.parse::<usize>().ok())
            .is_some_and(|length| length > max_body);
        let status = response.status();
        let content_type = response
            .headers()
            .get(CONTENT_TYPE)
            .and_then(|value| value.to_str().ok())
            .map(Into::into);
        let location = response
            .headers()
            .get(LOCATION)
            .and_then(|value| value.to_str().ok())
            .filter(|value| value.len() <= 16 * 1_024)
            .map(Into::into);
        if declared_oversize {
            return Ok(DriveHttpResponse {
                status,
                content_type,
                location,
                oversize: true,
                body_lost: None,
                body: Vec::new(),
            });
        }
        let mut body = Vec::new();
        // The status is known: a failure from here on is an answer that did
        // not arrive whole, not a request that never left. The status is kept
        // and handed back with the loss, so a change that was confirmed (2xx)
        // is not reported as lost and a refusal (4xx) stays a refusal.
        let mut body_lost = None;
        loop {
            match response.chunk().await {
                Ok(Some(chunk)) => {
                    let next = body.len().saturating_add(chunk.len());
                    if next > max_body {
                        return Ok(DriveHttpResponse {
                            status,
                            content_type,
                            location,
                            oversize: true,
                            body_lost: None,
                            body: Vec::new(),
                        });
                    }
                    body.extend_from_slice(&chunk);
                }
                Ok(None) => break,
                Err(error) => {
                    body_lost = Some(if error.is_timeout() {
                        DriveErrorCode::Timeout
                    } else {
                        DriveErrorCode::ConnectionLost
                    });
                    body = Vec::new();
                    break;
                }
            }
        }
        Ok(DriveHttpResponse {
            status,
            content_type,
            location,
            oversize: false,
            body_lost,
            body,
        })
    }
}

/// The one way this family builds its HTTP client. No redirect is followed
/// (a Graph content redirect is read and validated by hand), and reqwest's own
/// protocol-level retries are off: a change is sent exactly once, and a
/// request that may have reached Graph is never silently sent again.
fn base_client_builder() -> reqwest::ClientBuilder {
    crate::egress::client_builder()
        .redirect(reqwest::redirect::Policy::none())
        .retry(reqwest::retry::never())
        .connect_timeout(CONNECT_TIMEOUT)
        .timeout(REQUEST_TIMEOUT)
        .pool_idle_timeout(POOL_IDLE_TIMEOUT)
        .pool_max_idle_per_host(MAX_IDLE_PER_HOST)
        .user_agent(USER_AGENT_VALUE)
}

/// A transport to a plain-HTTP server on this machine, for the tests that
/// need a real socket (size caps and failure causes at the boundary). It is
/// the production client but for TLS.
#[cfg(test)]
pub(in crate::toolkits) fn plain_http_transport() -> Arc<dyn DriveTransport> {
    let http = base_client_builder()
        .no_proxy()
        .build_for_run()
        .expect("plain HTTP test client");
    Arc::new(ReqwestDriveTransport { http })
}

/// The signed-in person's Graph, for the files of a drive.
pub(in crate::toolkits) struct GraphWire {
    access_token: Zeroizing<String>,
    transport: Arc<dyn DriveTransport>,
    /// The hosts of the organization, once the family knows them. Until then
    /// no transfer is made.
    hosts: OnceLock<TenantHosts>,
}

/// The two hosts on which `SharePoint` keeps the files of one organization:
/// `contoso.sharepoint.com` for its sites, `contoso-my.sharepoint.com` for the
/// `OneDrive` of its people.
struct TenantHosts {
    sites: String,
    people: String,
}

impl TenantHosts {
    /// From either of the two; `None` for any other host.
    fn of(host: &str) -> Option<Self> {
        let host = host.to_ascii_lowercase();
        let label = host.strip_suffix(SHAREPOINT_SUFFIX)?;
        let name = label.strip_suffix("-my").unwrap_or(label);
        (!name.is_empty() && !name.contains('.')).then(|| Self {
            sites: format!("{name}{SHAREPOINT_SUFFIX}"),
            people: format!("{name}-my{SHAREPOINT_SUFFIX}"),
        })
    }

    fn has(&self, host: &str) -> bool {
        host.eq_ignore_ascii_case(&self.sites) || host.eq_ignore_ascii_case(&self.people)
    }
}

impl GraphWire {
    pub(in crate::toolkits::families) fn new(
        access_token: Zeroizing<String>,
    ) -> Result<Self, DriveError> {
        let http = base_client_builder()
            .https_only(true)
            .build_for_run()
            .map_err(|_| invalid_configuration())?;
        Ok(Self::over(
            access_token,
            Arc::new(ReqwestDriveTransport { http }),
        ))
    }

    pub(in crate::toolkits::families) fn over(
        access_token: Zeroizing<String>,
        transport: Arc<dyn DriveTransport>,
    ) -> Self {
        Self {
            access_token,
            transport,
            hosts: OnceLock::new(),
        }
    }

    /// Files are fetched from and sent to the organization that keeps its
    /// sites or drives on this host, and nowhere else. The host is the one of
    /// the configured site, or of the drive as Graph describes it; never one
    /// that a model or a file names. The first one stays.
    pub(in crate::toolkits::families) fn trust_tenant_of(&self, host: &str) {
        if let Some(hosts) = TenantHosts::of(host) {
            drop(self.hosts.set(hosts));
        }
    }

    /// Whether bytes may go to or come from an address that Graph handed
    /// back: a download, an upload session, the progress of a copy.
    pub(in crate::toolkits::families) fn require_transfer_url(
        &self,
        url: &Url,
    ) -> Result<(), DriveError> {
        validate_transfer_url(url)?;
        let own = self
            .hosts
            .get()
            .zip(url.host_str())
            .is_some_and(|(hosts, host)| hosts.has(host));
        if own {
            Ok(())
        } else {
            Err(file_refused(OTHER_TENANT))
        }
    }

    /// The token, which no error sentence may carry.
    pub(in crate::toolkits::families) fn redaction(&self) -> McpErrorRedaction {
        McpErrorRedaction::new([self.access_token.as_str()], "")
    }

    pub(in crate::toolkits::families) async fn get_json(
        &self,
        url: Url,
    ) -> Result<Map<String, Value>, DriveError> {
        let response = self.execute(url, "application/json").await?;
        require_success(response.status)?;
        require_content_type(response.content_type.as_deref(), "application/json")?;
        serde_json::from_slice::<Value>(&response.body)
            .map_err(|_| invalid_response())?
            .as_object()
            .cloned()
            .ok_or_else(invalid_response)
    }

    pub(in crate::toolkits::families) async fn execute(
        &self,
        url: Url,
        accept: &'static str,
    ) -> Result<DriveHttpResponse, DriveError> {
        self.send(GraphCall::get(url, accept)).await
    }

    /// One call to Graph under the delegated bearer (and only there: the
    /// URL must be a Graph v1.0 address).
    pub(in crate::toolkits::families) async fn send(
        &self,
        call: GraphCall,
    ) -> Result<DriveHttpResponse, DriveError> {
        validate_graph_url(&call.url)?;
        let mut request = base_request(call.method, call.url, call.accept);
        let bearer = zeroize::Zeroizing::new(format!("Bearer {}", self.access_token.as_str()));
        let mut authorization =
            HeaderValue::from_str(&bearer).map_err(|_| invalid_configuration())?;
        authorization.set_sensitive(true);
        request.headers_mut().insert(AUTHORIZATION, authorization);
        if let Some(prefer) = call.prefer {
            request.headers_mut().insert(
                HeaderName::from_static("prefer"),
                HeaderValue::from_static(prefer),
            );
        }
        attach_headers(&mut request, call.headers);
        attach_body(&mut request, call.body, call.timeout);
        let response = self
            .transport
            .execute_bounded(request, call.max_body)
            .await?;
        refuse_oversize(response, call.keep_oversize)
    }

    /// One call to an address Graph handed back (a pre-authenticated download
    /// or upload session URL): no bearer, and only a host of the organization.
    pub(in crate::toolkits::families) async fn send_transfer(
        &self,
        call: GraphCall,
    ) -> Result<DriveHttpResponse, DriveError> {
        self.require_transfer_url(&call.url)?;
        let mut request = base_request(call.method, call.url, call.accept);
        attach_headers(&mut request, call.headers);
        attach_body(&mut request, call.body, call.timeout);
        let response = self
            .transport
            .execute_bounded(request, call.max_body)
            .await?;
        refuse_oversize(response, call.keep_oversize)
    }
}

/// One call to Graph or to an address it returned.
pub(in crate::toolkits::families) struct GraphCall {
    pub(in crate::toolkits::families) method: Method,
    pub(in crate::toolkits::families) url: Url,
    pub(in crate::toolkits::families) accept: &'static str,
    /// The body and its media type.
    pub(in crate::toolkits::families) body: Option<(&'static str, Vec<u8>)>,
    pub(in crate::toolkits::families) prefer: Option<&'static str>,
    /// Extra headers (`Content-Range`, `If-Match`).
    pub(in crate::toolkits::families) headers: Vec<(HeaderName, HeaderValue)>,
    pub(in crate::toolkits::families) timeout: Option<Duration>,
    pub(in crate::toolkits::families) max_body: usize,
    /// A change keeps an oversize answer so it can read the status first.
    pub(in crate::toolkits::families) keep_oversize: bool,
}

impl GraphCall {
    pub(in crate::toolkits::families) fn get(url: Url, accept: &'static str) -> Self {
        Self::new(Method::GET, url, accept)
    }

    pub(in crate::toolkits::families) fn new(
        method: Method,
        url: Url,
        accept: &'static str,
    ) -> Self {
        Self {
            method,
            url,
            accept,
            body: None,
            prefer: None,
            headers: Vec::new(),
            timeout: None,
            max_body: MAX_RESPONSE_BYTES,
            keep_oversize: false,
        }
    }

    /// An answer over the cap comes back flagged instead of as an error: for
    /// a call that changes something, whose status is true whatever the size.
    pub(in crate::toolkits::families) fn tolerate_oversize(mut self) -> Self {
        self.keep_oversize = true;
        self
    }

    pub(in crate::toolkits::families) fn body(
        mut self,
        content_type: &'static str,
        bytes: Vec<u8>,
    ) -> Self {
        self.body = Some((content_type, bytes));
        self
    }

    pub(in crate::toolkits::families) fn timeout(mut self, timeout: Duration) -> Self {
        self.timeout = Some(timeout);
        self
    }

    pub(in crate::toolkits::families) fn max_body(mut self, max_body: usize) -> Self {
        self.max_body = max_body;
        self
    }
}

/// What a call makes of an answer that is over the cap or lost its body. A
/// change keeps both (its status decides). A read cannot use either: an
/// oversize answer is an error, and so is a lost body behind a success status;
/// a lost body behind a refusal keeps the refusal's status for the caller.
fn refuse_oversize(
    response: DriveHttpResponse,
    keep: bool,
) -> Result<DriveHttpResponse, DriveError> {
    if keep {
        return Ok(response);
    }
    if response.oversize {
        return Err(resource_exhausted());
    }
    match response.body_lost {
        Some(DriveErrorCode::Timeout) if response.status.is_success() => Err(timeout()),
        Some(_) if response.status.is_success() => Err(connection_lost()),
        _ => Ok(response),
    }
}

fn base_request(method: Method, url: Url, accept: &'static str) -> Request {
    let mut request = Request::new(method, url);
    request
        .headers_mut()
        .insert(ACCEPT, HeaderValue::from_static(accept));
    request
        .headers_mut()
        .insert(USER_AGENT, HeaderValue::from_static(USER_AGENT_VALUE));
    request
}

fn attach_headers(request: &mut Request, headers: Vec<(HeaderName, HeaderValue)>) {
    for (name, value) in headers {
        request.headers_mut().insert(name, value);
    }
}

fn attach_body(
    request: &mut Request,
    body: Option<(&'static str, Vec<u8>)>,
    timeout: Option<Duration>,
) {
    if let Some((content_type, bytes)) = body {
        request
            .headers_mut()
            .insert(CONTENT_TYPE, HeaderValue::from_static(content_type));
        *request.body_mut() = Some(reqwest::Body::from(bytes));
    }
    if let Some(timeout) = timeout {
        *request.timeout_mut() = Some(timeout);
    }
}

/// The address of a file transfer Graph handed back: `https`, on a
/// `*.sharepoint.com` host, with no credentials, port or fragment. Anything
/// else is refused, so a crafted answer cannot make this process fetch
/// elsewhere.
fn validate_transfer_url(url: &Url) -> Result<(), DriveError> {
    let on_sharepoint = url.host_str().is_some_and(|host| {
        let host = host.to_ascii_lowercase();
        host.len() > SHAREPOINT_SUFFIX.len() && host.ends_with(SHAREPOINT_SUFFIX)
    });
    if url.scheme() != "https"
        || !on_sharepoint
        || url.port().is_some()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.fragment().is_some()
        || url.as_str().len() > 16 * 1_024
    {
        return Err(invalid_response());
    }
    Ok(())
}

pub(in crate::toolkits::families) fn graph_url(segments: &[&str]) -> Result<Url, DriveError> {
    let mut url = Url::parse(GRAPH_BASE).map_err(|_| invalid_configuration())?;
    {
        let mut path = url
            .path_segments_mut()
            .map_err(|()| invalid_configuration())?;
        path.pop_if_empty();
        for segment in segments {
            validate_segment(segment)?;
            path.push(segment);
        }
    }
    Ok(url)
}

pub(in crate::toolkits::families) fn validate_segment(value: &str) -> Result<(), DriveError> {
    if value.is_empty()
        || value.len() > 8 * 1_024
        || value == ".."
        || value.chars().any(char::is_control)
    {
        return Err(invalid_input());
    }
    Ok(())
}

pub(in crate::toolkits::families) fn set_query(url: &mut Url, values: &[(&str, &str)]) {
    url.query_pairs_mut().clear().extend_pairs(values);
}

pub(in crate::toolkits::families) fn set_owned_query(url: &mut Url, values: &[(&str, String)]) {
    url.query_pairs_mut()
        .clear()
        .extend_pairs(values.iter().map(|(name, value)| (*name, value.as_str())));
}

pub(in crate::toolkits::families) fn parse_next_link(value: &str) -> Result<Url, DriveError> {
    if value.len() > 16 * 1_024 || value.contains('\\') {
        return Err(invalid_response());
    }
    let url = Url::parse(value).map_err(|_| invalid_response())?;
    validate_graph_url(&url)?;
    Ok(url)
}

fn validate_graph_url(url: &Url) -> Result<(), DriveError> {
    if url.scheme() != "https"
        || url.host_str() != Some("graph.microsoft.com")
        || url.port().is_some()
        || !url.username().is_empty()
        || url.password().is_some()
        || !url.path().starts_with("/v1.0/")
        || url.fragment().is_some()
    {
        return Err(invalid_configuration());
    }
    Ok(())
}

pub(in crate::toolkits::families) fn required_values(
    object: &Map<String, Value>,
) -> Result<&[Value], DriveError> {
    object
        .get("value")
        .and_then(Value::as_array)
        .map(Vec::as_slice)
        .ok_or_else(invalid_response)
}

pub(in crate::toolkits::families) fn required_json_text<'a>(
    object: &'a Map<String, Value>,
    name: &str,
    limit: usize,
) -> Result<&'a str, DriveError> {
    let value = object
        .get(name)
        .and_then(Value::as_str)
        .filter(|value| !value.is_empty() && value.len() <= limit)
        .ok_or_else(invalid_response)?;
    if value.chars().any(char::is_control) {
        return Err(invalid_response());
    }
    Ok(value)
}

pub(in crate::toolkits::families) fn optional_json_text<'a>(
    object: &'a Map<String, Value>,
    name: &str,
    limit: usize,
) -> Result<&'a str, DriveError> {
    match object.get(name) {
        None | Some(Value::Null) => Ok(""),
        Some(Value::String(value))
            if value.len() <= limit && !value.chars().any(char::is_control) =>
        {
            Ok(value)
        }
        Some(_) => Err(invalid_response()),
    }
}

pub(in crate::toolkits::families) fn require_success(status: StatusCode) -> Result<(), DriveError> {
    match status.as_u16() {
        200..=299 => Ok(()),
        401 => Err(authentication()),
        403 => Err(authorization()),
        404 => Err(not_found()),
        408 | 504 => Err(timeout()),
        429 => Err(rate_limited()),
        500..=599 => Err(dependency_unavailable()),
        _ => Err(invalid_response()),
    }
}

/// The status of a CHANGE, one cause each. A refusal for too many requests
/// (429) was not applied. Any server failure after the request went out (408,
/// 500, 502, 503, 504, anything unlisted) may have been: Graph documents 503
/// as a busy service, not as a promise that nothing was done.
pub(in crate::toolkits::families) fn require_effect_success(
    status: StatusCode,
) -> Result<(), DriveError> {
    match status.as_u16() {
        200..=299 => Ok(()),
        401 => Err(authentication()),
        403 => Err(authorization()),
        404 => Err(not_found()),
        409 => Err(conflict()),
        412 => Err(changed_in_between()),
        423 => Err(locked()),
        413 => Err(resource_exhausted()),
        429 => Err(rate_limited()),
        // Any other refusal (400, 415, 422, 410 Gone, 416 Range Not Satisfiable, ...) is a
        // definite one: Graph looked at the request and said no.
        400..=499 => Err(invalid_input()),
        _ => Err(outcome_unknown()),
    }
}

pub(in crate::toolkits::families) fn require_content_type(
    value: Option<&str>,
    expected: &str,
) -> Result<(), DriveError> {
    value
        .and_then(|value| value.split(';').next())
        .map(str::trim)
        .is_some_and(|value| value.eq_ignore_ascii_case(expected))
        .then_some(())
        .ok_or_else(invalid_response)
}

pub(in crate::toolkits::families) fn require_html(value: Option<&str>) -> Result<(), DriveError> {
    value
        .and_then(|value| value.split(';').next())
        .map(str::trim)
        .is_some_and(|value| {
            value.eq_ignore_ascii_case("text/html")
                || value.eq_ignore_ascii_case("application/xhtml+xml")
        })
        .then_some(())
        .ok_or_else(invalid_response)
}

pub(in crate::toolkits::families) fn validate_output(value: &Value) -> Result<(), DriveError> {
    let bytes = serde_json::to_vec(value).map_err(|_| invalid_response())?;
    if bytes.len() > MAX_OUTPUT_BYTES {
        return Err(resource_exhausted());
    }
    Ok(())
}

/// A transport failure by what is known of how far the request got: a
/// refused or failed connection never carried it (Graph is unavailable); a
/// timeout, or any failure after the connection was up, may have (the answer
/// was lost), which a change reports as an unknown outcome.
fn map_reqwest_error(error: &reqwest::Error) -> DriveError {
    if error.is_connect() {
        dependency_unavailable()
    } else if error.is_timeout() {
        timeout()
    } else if error.is_request() || error.is_body() {
        connection_lost()
    } else {
        invalid_response()
    }
}

pub(in crate::toolkits::families) const fn invalid_configuration() -> DriveError {
    DriveError {
        code: DriveErrorCode::InvalidConfiguration,
        detail: None,
    }
}

pub(in crate::toolkits::families) const fn invalid_input() -> DriveError {
    DriveError {
        code: DriveErrorCode::InvalidInput,
        detail: None,
    }
}

const fn authentication() -> DriveError {
    DriveError {
        code: DriveErrorCode::Authentication,
        detail: None,
    }
}

const fn authorization() -> DriveError {
    DriveError {
        code: DriveErrorCode::Authorization,
        detail: None,
    }
}

pub(in crate::toolkits::families) const fn not_found() -> DriveError {
    DriveError {
        code: DriveErrorCode::NotFound,
        detail: None,
    }
}

/// The person has no drive of their own.
pub(in crate::toolkits::families) const fn no_own_drive() -> DriveError {
    DriveError {
        code: DriveErrorCode::NotFound,
        detail: Some(
            "Microsoft has no OneDrive for the signed-in person; the person must open OneDrive once in the browser, or an administrator must give a licence that has it",
        ),
    }
}

const fn rate_limited() -> DriveError {
    DriveError {
        code: DriveErrorCode::RateLimited,
        detail: None,
    }
}

const fn timeout() -> DriveError {
    DriveError {
        code: DriveErrorCode::Timeout,
        detail: None,
    }
}

pub(super) const fn dependency_unavailable() -> DriveError {
    DriveError {
        code: DriveErrorCode::DependencyUnavailable,
        detail: None,
    }
}

pub(in crate::toolkits::families) const fn invalid_response() -> DriveError {
    DriveError {
        code: DriveErrorCode::InvalidResponse,
        detail: None,
    }
}

/// The change carried the version it was meant for, and that is not the
/// version Graph has.
const fn changed_in_between() -> DriveError {
    DriveError {
        code: DriveErrorCode::Conflict,
        detail: Some(
            "nothing was done: somebody changed the item in between. Look at it again before you repeat the change",
        ),
    }
}

const fn locked() -> DriveError {
    DriveError {
        code: DriveErrorCode::Conflict,
        detail: Some(
            "nothing was done: the item is locked, for example because a person has the file open. Try again when it is closed",
        ),
    }
}

pub(super) const fn conflict() -> DriveError {
    DriveError {
        code: DriveErrorCode::Conflict,
        detail: None,
    }
}

const fn outcome_unknown() -> DriveError {
    DriveError {
        code: DriveErrorCode::OutcomeUnknown,
        detail: None,
    }
}

pub(in crate::toolkits::families) const fn connection_lost() -> DriveError {
    DriveError {
        code: DriveErrorCode::ConnectionLost,
        detail: None,
    }
}

/// A resumable upload the session would not complete: a definite failure
/// (nothing is saved; the session was cancelled).
pub(super) const fn upload_incomplete() -> DriveError {
    DriveError {
        code: DriveErrorCode::DependencyUnavailable,
        detail: Some(
            "SharePoint did not accept the whole file, so the upload was cancelled and nothing was saved",
        ),
    }
}

pub(in crate::toolkits::families) const fn file_refused(detail: &'static str) -> DriveError {
    DriveError {
        code: DriveErrorCode::FileRefused,
        detail: Some(detail),
    }
}

pub(in crate::toolkits::families) const fn resource_exhausted() -> DriveError {
    DriveError {
        code: DriveErrorCode::ResourceExhausted,
        detail: None,
    }
}
