//! The platform operations one local turn uses (client contract 1.5/1.6,
//! `services/elitea-main/API_CONTRACT.md`), over HTTPS with the native
//! access token.
//!
//! The bearer goes to the connected deployment's origin and nowhere else:
//! every URL here is built from [`Credentials::bearer`]'s origin, and no
//! redirect is followed. Errors keep the server's machine code and its
//! human message, never a response body or a header.

use elitea_object_ids::{
    ApplicationId, ApplicationVersionId, ConversationId, MessageId, ParticipantId, ProjectId,
    SkillId, ToolkitId, UserId,
};
use std::time::Duration;

use async_trait::async_trait;
use reqwest::{Method, StatusCode};
use serde::Deserialize;
use serde::de::DeserializeOwned;
use serde_json::{Map, Value};

use super::turn::DefaultVersions;
use crate::tokens::CLIENT_VERSION_HEADER;

/// How long one platform request may take. A remote toolkit call waits up
/// to 60 s on the server before it answers 504.
pub const API_TIMEOUT: Duration = Duration::from_secs(90);

/// A usable credential for the connected deployment.
#[derive(Clone)]
pub struct Bearer {
    /// The deployment origin (`https://host[:port]`), no trailing slash.
    pub origin: String,
    pub token: String,
}

impl std::fmt::Debug for Bearer {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Bearer")
            .field("origin", &self.origin)
            .field("token", &"<redacted>")
            .finish()
    }
}

/// Where the D0 host gets its access token (the stored device session).
#[async_trait]
pub trait Credentials: Send + Sync {
    /// The current token; `Err` when not connected or signed out.
    async fn bearer(&self) -> Result<Bearer, ApiError>;
    /// A fresh token after the platform answered 401.
    async fn refreshed(&self) -> Result<Bearer, ApiError>;
    /// Whose session the tokens are of right now (the deployment and the
    /// sign-in), `None` when signed out. A sign-out, a new sign-in or
    /// another deployment changes it; a token refresh does not.
    fn identity(&self) -> Option<String>;
    /// The assembler signature of one local-turn model request (ADR-0058
    /// E9.10b, `crate::assembler_key`): unpadded base64url Ed25519 over the
    /// execution id, the digest of `body` (the exact bytes sent) and
    /// `part_kinds`. `None`, the default, for a device with no registered
    /// key: the request goes unsigned.
    fn assembler_signature(
        &self,
        _execution_id: &str,
        _body: &[u8],
        _part_kinds: &str,
    ) -> Option<String> {
        None
    }
}

fn identity_changed() -> ApiError {
    ApiError::local(
        "identity_changed",
        "You signed out or signed in again since this turn started, so it was stopped.",
    )
}

/// Credentials held to the identity a turn started under: once the person
/// signs out, signs in again or connects to another deployment, every
/// request of the turn is refused (`identity_changed`) rather than sent
/// with the new session's token.
pub struct PinnedCredentials {
    inner: std::sync::Arc<dyn Credentials>,
    identity: String,
}

impl PinnedCredentials {
    /// Pin to the identity signed in now.
    ///
    /// # Errors
    ///
    /// `not_signed_in` when no one is.
    pub fn current(inner: std::sync::Arc<dyn Credentials>) -> Result<Self, ApiError> {
        let identity = inner
            .identity()
            .ok_or_else(|| ApiError::local("not_signed_in", "Sign in to the deployment first."))?;
        Ok(Self { inner, identity })
    }

    fn check(&self) -> Result<(), ApiError> {
        if self.inner.identity().as_deref() == Some(self.identity.as_str()) {
            Ok(())
        } else {
            Err(identity_changed())
        }
    }
}

#[async_trait]
impl Credentials for PinnedCredentials {
    async fn bearer(&self) -> Result<Bearer, ApiError> {
        self.check()?;
        let bearer = self.inner.bearer().await?;
        // Checked again: the session may have changed while the token was read.
        self.check()?;
        Ok(bearer)
    }

    async fn refreshed(&self) -> Result<Bearer, ApiError> {
        self.check()?;
        let bearer = self.inner.refreshed().await?;
        self.check()?;
        Ok(bearer)
    }

    fn identity(&self) -> Option<String> {
        self.inner.identity()
    }

    /// Signed only under the identity the turn started with.
    fn assembler_signature(
        &self,
        execution_id: &str,
        body: &[u8],
        part_kinds: &str,
    ) -> Option<String> {
        self.check().ok()?;
        self.inner
            .assembler_signature(execution_id, body, part_kinds)
    }
}

impl PinnedCredentials {
    /// The identity these credentials are pinned to (whose caches a turn
    /// may use).
    #[must_use]
    pub fn pinned_identity(&self) -> &str {
        &self.identity
    }
}

/// A refused or failed platform call.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ApiError {
    /// HTTP status, `None` when no answer arrived.
    pub status: Option<u16>,
    /// The server's machine code (`local_work_disabled`, …) or a local one
    /// (`network`, `invalid_response`, `not_signed_in`).
    pub code: String,
    pub message: String,
    /// The refusal's `limit` (`continuations`, `spend`, `deadline`): which
    /// chain limit a `409 chain_limit_reached` names (ADR-0045).
    pub limit: Option<String>,
    /// The platform's support reference of the request that failed
    /// (`X-Elitea-Support-Ref`, else the body's `support_ref`; ADR-0058
    /// E8.13b): shown to the person with Copy, never logged here. `None`
    /// when no answer arrived (a local failure has none).
    pub support_ref: Option<String>,
}

impl ApiError {
    pub fn local(code: &str, message: impl Into<String>) -> Self {
        Self {
            status: None,
            code: code.to_owned(),
            message: message.into(),
            limit: None,
            support_ref: None,
        }
    }
}

/// The header every platform answer names its request with (ADR-0058 §11).
pub const SUPPORT_REF_HEADER: &str = "x-elitea-support-ref";

/// The longest support reference kept.
const MAX_SUPPORT_REF: usize = 128;

/// `value` when it can be shown and copied as a support reference: a plain
/// identifier (letters, digits, `_ . : -`), at most 128 bytes. Anything
/// else is dropped, so an answer cannot put markup or text in its place.
#[must_use]
pub fn safe_support_ref(value: &str) -> Option<String> {
    let value = value.trim();
    let plain = value
        .bytes()
        .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'.' | b':' | b'-'));
    (!value.is_empty() && value.len() <= MAX_SUPPORT_REF && plain).then(|| value.to_owned())
}

/// The support reference an answer's headers carry, when it is well formed.
#[must_use]
pub fn support_ref_header(headers: &reqwest::header::HeaderMap) -> Option<String> {
    headers
        .get(SUPPORT_REF_HEADER)
        .and_then(|value| value.to_str().ok())
        .and_then(safe_support_ref)
}

impl std::fmt::Display for ApiError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.message)
    }
}

/// An answer, whatever its status.
#[derive(Debug)]
pub struct Answer {
    pub status: u16,
    pub body: Value,
    /// The `ETag` header, when the platform sent one.
    pub etag: Option<String>,
    /// The `X-Elitea-Support-Ref` header, when well formed (ADR-0058
    /// E8.13b): the error of a failed answer carries it.
    pub support_ref: Option<String>,
}

impl Answer {
    /// An answer without a support reference header.
    #[must_use]
    pub fn new(status: u16, body: Value, etag: Option<String>) -> Self {
        Self {
            status,
            body,
            etag,
            support_ref: None,
        }
    }

    /// The same answer with the support reference its header carried.
    #[must_use]
    pub fn with_support_ref(mut self, support_ref: Option<String>) -> Self {
        self.support_ref = support_ref;
        self
    }

    fn error(&self) -> ApiError {
        let text = |key: &str| {
            self.body
                .get(key)
                .and_then(Value::as_str)
                .map(str::to_owned)
        };
        let mut code = text("error").unwrap_or_else(|| format!("http_{}", self.status));
        // A refused unattended grant names the field and the reason: the
        // person reads which limit the platform refused.
        let message = if code == super::unattended::GRANT_REFUSED {
            super::unattended::refusal_message(text("field").as_deref(), text("reason").as_deref())
        } else {
            text("message").unwrap_or_else(|| format!("the platform answered HTTP {}", self.status))
        };
        if code == super::unattended::GRANT_REFUSED && text("reason").as_deref() == Some("disabled")
        {
            code = super::unattended::GRANTS_OFF.to_owned();
        }
        ApiError {
            status: Some(self.status),
            code,
            message,
            // Only a known limit name; anything else is dropped.
            limit: text("limit")
                .filter(|limit| matches!(limit.as_str(), "continuations" | "spend" | "deadline")),
            // The header first: a body from a proxy in front of Main has none.
            support_ref: self
                .support_ref
                .clone()
                .or_else(|| text("support_ref").as_deref().and_then(safe_support_ref)),
        }
    }

    fn into_ok<T: DeserializeOwned>(self) -> Result<T, ApiError> {
        if !(200..300).contains(&self.status) {
            return Err(self.error());
        }
        serde_json::from_value(self.body).map_err(|_| {
            ApiError::local(
                "invalid_response",
                "the platform's answer did not have the expected shape",
            )
        })
    }
}

/// `resolveApplicationVersion` (decision 5a).
#[derive(Clone, Debug, Deserialize)]
pub struct ResolvedVersion {
    #[serde(default)]
    pub withheld_secrets: Vec<String>,
    #[serde(default)]
    pub project_context_withheld: bool,
    pub version_details: Map<String, Value>,
}

/// What a (conditional) `resolved_version` read answered.
#[derive(Clone, Debug)]
pub enum Revalidated {
    /// The copy the caller holds is current (304, or 200 with its tag).
    NotModified,
    /// The document, and its tag when the platform sent one.
    Fresh {
        resolved: ResolvedVersion,
        etag: Option<String>,
    },
}

/// `startLocalTurn` (decision 5c).
#[derive(Clone, Debug, Deserialize)]
pub struct LocalTurnStarted {
    pub execution_id: String,
    pub question_id: String,
    pub response_message_id: String,
    pub memory_recall: MemoryRecall,
    /// The chain of an unattended turn, as the platform admitted it.
    #[serde(default)]
    pub unattended: Option<super::unattended::StartedChain>,
    /// The project's computer use settings (contract 1.41); absent from an
    /// older platform, which never uploads screenshots.
    #[serde(default)]
    pub computer_use: ComputerUseStarted,
    /// The participant that answers this turn, as Main routed it (contract
    /// 1.47: the floor may answer another agent first).
    #[serde(default)]
    pub participant_id: Option<ParticipantId>,
    /// Where the answering agent runs (contract 1.47): `cloud` relays the
    /// turn to the cloud; absent or anything else is `local`.
    #[serde(default)]
    pub executor: Option<String>,
    /// The routed order of the person's message in a thread with several
    /// agents (ADR-0050 decision 7f, contract 1.47); absent otherwise.
    #[serde(default)]
    pub floor: Option<FloorStarted>,
    /// A turn another agent handed the floor to (ADR-0061 decision 3c,
    /// contract 1.68): Main's framed input and the handing agent; absent
    /// otherwise.
    #[serde(default)]
    pub hand_off: Option<HandOffStarted>,
}

impl LocalTurnStarted {
    /// The agent answers in the cloud, not with the workspace.
    #[must_use]
    pub fn runs_in_cloud(&self) -> bool {
        self.executor.as_deref() == Some(EXECUTOR_CLOUD)
    }

    /// The thread's agents, from the routed order or the hand-off.
    #[must_use]
    pub fn thread_agents(&self) -> &[FloorAgent] {
        if let Some(floor) = &self.floor {
            return &floor.agents;
        }
        self.hand_off
            .as_ref()
            .map_or(&[][..], |hand| hand.agents.as_slice())
    }

    /// The person's message this turn belongs to: the routed message's
    /// question, or the one the hand-off continues (`hand_question`, the
    /// request's `floor_turn.question_id`).
    #[must_use]
    pub fn message_question<'a>(&'a self, hand_question: Option<&'a str>) -> Option<&'a str> {
        self.floor
            .as_ref()
            .map(|floor| floor.question_id.as_str())
            .or_else(|| self.hand_off.as_ref().and(hand_question))
    }
}

/// `LocalTurnStarted.hand_off` (ADR-0061 decision 3c).
#[derive(Clone, Debug, Default, Deserialize, PartialEq, Eq)]
pub struct HandOffStarted {
    pub hand_id: String,
    pub from_participant_id: ParticipantId,
    #[serde(default)]
    pub from_name: String,
    /// The handing agent's message, as Main stored it.
    #[serde(default)]
    pub message: String,
    /// The model's input: Main's untrusted preamble and the fenced message.
    /// The host never builds it.
    pub user_input: String,
    /// The thread's agents.
    #[serde(default)]
    pub agents: Vec<FloorAgent>,
}

/// One agent `handLocalFloor` queued, in Main's order.
#[derive(Clone, Debug, Default, Deserialize, PartialEq, Eq)]
pub struct HandedTo {
    pub participant_id: ParticipantId,
    #[serde(default)]
    pub name: String,
    pub hand_id: String,
}

/// `handLocalFloor`'s answer (the worker's `RuntimeHandFloorResult` shape
/// with the queued hands' ids).
#[derive(Clone, Debug, Default, Deserialize, PartialEq, Eq)]
pub struct HandFloorAnswer {
    #[serde(default)]
    pub handed_to: Vec<HandedTo>,
    /// The loop guard that stopped the exchange; empty when none did.
    #[serde(default)]
    pub stopped: String,
    /// What the model reads.
    #[serde(default)]
    pub message: String,
}

/// `LocalTurnStarted.executor` of a cloud agent.
pub const EXECUTOR_CLOUD: &str = "cloud";

/// `LocalTurnStarted.floor` (ADR-0050 decision 7f).
#[derive(Clone, Debug, Default, Deserialize, PartialEq, Eq)]
pub struct FloorStarted {
    /// The person's message; each later turn names it.
    pub question_id: String,
    /// This turn's index in `targets`.
    #[serde(default)]
    pub position: usize,
    /// The agents that answer the message, in order.
    #[serde(default)]
    pub targets: Vec<ParticipantId>,
    /// The thread's agents.
    #[serde(default)]
    pub agents: Vec<FloorAgent>,
}

impl FloorStarted {
    /// The next agent of the routed order, after this turn's, and its
    /// position; `None` when this turn's is the last.
    #[must_use]
    pub fn next(&self) -> Option<(usize, ParticipantId)> {
        let position = self.position.checked_add(1)?;
        self.targets.get(position).map(|id| (position, *id))
    }

    /// The display name of the agent `participant_id`, else empty.
    #[must_use]
    pub fn name_of(&self, participant_id: ParticipantId) -> &str {
        self.agents
            .iter()
            .find(|agent| agent.participant_id == participant_id)
            .map_or("", |agent| agent.name.as_str())
    }
}

/// One agent of a desktop thread.
#[derive(Clone, Debug, Default, Deserialize, PartialEq, Eq)]
pub struct FloorAgent {
    pub participant_id: ParticipantId,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub executor: String,
    /// The agent's application in this project (contract 2.0), to tell a
    /// nested-agent tool that is a thread member; absent for another
    /// project's agent or an older platform.
    #[serde(default, deserialize_with = "elitea_object_ids::lenient")]
    pub application_id: Option<ApplicationId>,
}

/// An agent participant of a conversation, by participant id: what a later
/// turn of a routed message runs (ADR-0050 decision 7f).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct FloorTarget {
    pub participant_id: ParticipantId,
    pub application_id: ApplicationId,
    pub version_id: ApplicationVersionId,
    /// It runs in the cloud (`entity_settings.executor: cloud`).
    pub cloud: bool,
}

/// `LocalTurnStarted.computer_use` (ADR-0047 decision 9).
#[derive(Clone, Debug, Default, Deserialize)]
pub struct ComputerUseStarted {
    /// The project's `computer_use_upload_screenshots`: upload each
    /// screenshot as a run artifact. Default off.
    #[serde(default)]
    pub upload_screenshots: bool,
}

#[derive(Clone, Debug, Default, Deserialize)]
pub struct MemoryRecall {
    /// Appended to the instructions after one blank line; the commit
    /// stamps the count server-side.
    #[serde(default)]
    pub text: String,
}

/// The platform client of one turn.
pub struct PlatformApi {
    http: crate::net::SharedHttp,
    credentials: std::sync::Arc<dyn Credentials>,
    client_version: String,
}

impl PlatformApi {
    /// A client of its own (tests); the app passes its one client, [`Self::shared`].
    ///
    /// # Errors
    ///
    /// Never today; kept for the callers that build one.
    #[cfg(test)]
    pub fn new(
        credentials: std::sync::Arc<dyn Credentials>,
        client_version: &str,
    ) -> Result<Self, ApiError> {
        Ok(Self::shared(
            crate::net::SharedHttp::new(client_version),
            credentials,
            client_version,
        ))
    }

    /// On the app's one client (src/net.rs): no redirects, its User-Agent,
    /// and [`API_TIMEOUT`] per request.
    #[must_use]
    pub fn shared(
        http: crate::net::SharedHttp,
        credentials: std::sync::Arc<dyn Credentials>,
        client_version: &str,
    ) -> Self {
        Self {
            http,
            credentials,
            client_version: client_version.to_owned(),
        }
    }

    /// The same client with other credentials (one turn's pinned ones).
    #[must_use]
    pub fn with_credentials(&self, credentials: std::sync::Arc<dyn Credentials>) -> Self {
        Self {
            http: self.http.clone(),
            credentials,
            client_version: self.client_version.clone(),
        }
    }

    /// The shared client (awaits its first build).
    pub async fn http(&self) -> &reqwest::Client {
        self.http.client().await
    }

    #[must_use]
    pub fn credentials(&self) -> &std::sync::Arc<dyn Credentials> {
        &self.credentials
    }

    /// One request; a 401 is retried once with a refreshed token.
    ///
    /// # Errors
    ///
    /// No answer arrived, or the body is not JSON.
    pub async fn send(
        &self,
        method: Method,
        path: &str,
        body: Option<&Value>,
        headers: &[(&str, &str)],
    ) -> Result<Answer, ApiError> {
        let body = match body {
            Some(value) => Some(serde_json::to_vec(value).map_err(|_| {
                ApiError::local("invalid_request", "the request could not be encoded")
            })?),
            None => None,
        };
        self.send_bytes(method, path, body.as_deref(), headers)
            .await
    }

    /// [`Self::send`] with a body already encoded as JSON (one whose object
    /// keys must keep their order, which a `serde_json::Value` cannot).
    ///
    /// # Errors
    ///
    /// No answer arrived.
    pub async fn send_bytes(
        &self,
        method: Method,
        path: &str,
        body: Option<&[u8]>,
        headers: &[(&str, &str)],
    ) -> Result<Answer, ApiError> {
        let bearer = self.credentials.bearer().await?;
        let answer = self
            .send_with(&bearer, &method, path, body, headers)
            .await?;
        if answer.status != StatusCode::UNAUTHORIZED.as_u16() {
            return Ok(answer);
        }
        let bearer = self.credentials.refreshed().await?;
        self.send_with(&bearer, &method, path, body, headers).await
    }

    async fn send_with(
        &self,
        bearer: &Bearer,
        method: &Method,
        path: &str,
        body: Option<&[u8]>,
        headers: &[(&str, &str)],
    ) -> Result<Answer, ApiError> {
        let mut request = self
            .http
            .client()
            .await
            .request(method.clone(), format!("{}{path}", bearer.origin))
            .timeout(API_TIMEOUT)
            .bearer_auth(&bearer.token)
            .header(CLIENT_VERSION_HEADER, &self.client_version)
            .header("Accept", "application/json");
        for (name, value) in headers {
            request = request.header(*name, *value);
        }
        if let Some(body) = body {
            request = request
                .header(reqwest::header::CONTENT_TYPE, "application/json")
                .body(body.to_vec());
        }
        let response = request.send().await.map_err(|error| {
            if error.is_timeout() {
                ApiError::local("timeout", "the platform did not answer in time")
            } else {
                ApiError::local("network", "could not reach the platform")
            }
        })?;
        let status = response.status().as_u16();
        let etag = response
            .headers()
            .get(reqwest::header::ETAG)
            .and_then(|value| value.to_str().ok())
            .map(str::to_owned);
        // Read before the body consumes the response.
        let support_ref = support_ref_header(response.headers());
        let bytes = response
            .bytes()
            .await
            .map_err(|_| ApiError::local("network", "the platform's answer was cut off"))?;
        let body = if bytes.is_empty() {
            Value::Null
        } else {
            serde_json::from_slice(&bytes).unwrap_or(Value::Null)
        };
        Ok(Answer::new(status, body, etag).with_support_ref(support_ref))
    }

    /// The agent version resolved for execution, revalidated against
    /// `if_none_match` (the `ETag` of a copy the caller holds) when given.
    /// Every call is the platform's full read under the caller's
    /// permissions; only the body is spared when nothing changed.
    ///
    /// # Errors
    ///
    /// Refused (403, 404, 422 …) or failed.
    pub async fn resolved_version(
        &self,
        project_id: ProjectId,
        application_id: ApplicationId,
        version_id: ApplicationVersionId,
        if_none_match: Option<&str>,
    ) -> Result<Revalidated, ApiError> {
        let headers: Vec<(&str, &str)> = if_none_match
            .map(|etag| ("If-None-Match", etag))
            .into_iter()
            .collect();
        let answer = self
            .send(
                Method::GET,
                &format!(
                    "/api/v2/elitea_core/resolved_version/prompt_lib/{project_id}/{application_id}/{version_id}"
                ),
                None,
                &headers,
            )
            .await?;
        if answer.status == StatusCode::NOT_MODIFIED.as_u16() && if_none_match.is_some() {
            return Ok(Revalidated::NotModified);
        }
        // A server that ignores If-None-Match answers 200 with the same tag.
        if if_none_match.is_some() && answer.etag.as_deref() == if_none_match {
            return Ok(Revalidated::NotModified);
        }
        let etag = answer.etag.clone();
        Ok(Revalidated::Fresh {
            resolved: answer.into_ok()?,
            etag,
        })
    }

    /// The conversation's participant that answers with this agent version,
    /// and the conversation's UUID (the local turn route takes only that,
    /// while the UI may send either form of the chat id).
    ///
    /// # Errors
    ///
    /// The conversation cannot be read, has no UUID
    /// (`conversation_without_uuid`), or holds no participant for the agent
    /// (`agent_not_in_conversation`) or runs another version of it
    /// (`agent_version_mismatch`).
    pub async fn answering_participant(
        &self,
        project_id: ProjectId,
        conversation_id: &str,
        application_id: ApplicationId,
        version_id: ApplicationVersionId,
        participant_id: Option<ParticipantId>,
    ) -> Result<AnsweringParticipant, ApiError> {
        let detail: Value = self
            .send(
                Method::GET,
                &format!(
                    "/api/v2/elitea_core/conversation/prompt_lib/{project_id}/{}",
                    path_segment(conversation_id)?
                ),
                None,
                &[],
            )
            .await?
            .into_ok()?;
        let conversation_uuid = conversation_uuid(&detail)?;
        // The participant the turn named, when it is one of this agent
        // version (#1927); else the agent's participant by its version.
        let id = match participant_id
            .filter(|id| named_participant(&detail, application_id, version_id, *id))
        {
            Some(id) => id,
            None => participant_for(&detail, application_id, version_id)?,
        };
        Ok(AnsweringParticipant {
            id,
            application_id,
            conversation_uuid,
            chat_id: ConversationId::from_field(&detail, "id"),
            message_count: number_of(detail.get("message_count")),
            agents: agent_count(&detail),
            cloud: executor_of(&detail, id) == Some(EXECUTOR_CLOUD),
            answer_only: false,
        })
    }

    /// The conversation's newest `limit` message groups, oldest first, and
    /// its participants: the text a cloud agent of a desktop thread is
    /// relayed (ADR-0050 decision 7f). No tool steps are read.
    ///
    /// # Errors
    ///
    /// The conversation cannot be read.
    pub async fn conversation_text(
        &self,
        project_id: ProjectId,
        conversation_uuid: &str,
        limit: u32,
    ) -> Result<(Vec<Value>, Vec<Value>), ApiError> {
        let detail: Value = self
            .send(
                Method::GET,
                &format!(
                    "/api/v2/elitea_core/conversation/prompt_lib/{project_id}/{}?messages_limit={limit}",
                    path_segment(conversation_uuid)?
                ),
                None,
                &[],
            )
            .await?
            .into_ok()?;
        let mut groups: Vec<Value> = detail
            .get("message_groups")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default();
        // The platform answers newest first; the ids say nothing about the order.
        groups.reverse();
        Ok((groups, participants_of(&detail).to_vec()))
    }

    /// The agent participant `participant_id` of the conversation, with the
    /// agent and version it answers on (ADR-0050 decision 7f): a later turn
    /// of a routed message runs it. A participant pinned to no version runs
    /// its agent's default version (#1926), read from the agent.
    ///
    /// # Errors
    ///
    /// The conversation or the agent cannot be read, the conversation holds
    /// no agent participant `participant_id`, or an unpinned one's agent has
    /// no version (`agent_not_in_conversation`).
    pub async fn floor_target(
        &self,
        project_id: ProjectId,
        conversation_id: &str,
        participant_id: ParticipantId,
        defaults: &DefaultVersions,
    ) -> Result<FloorTarget, ApiError> {
        let detail: Value = self
            .send(
                Method::GET,
                &format!(
                    "/api/v2/elitea_core/conversation/prompt_lib/{project_id}/{}",
                    path_segment(conversation_id)?
                ),
                None,
                &[],
            )
            .await?
            .into_ok()?;
        let found = floor_target_in(&detail, participant_id)?;
        if let Some(version_id) = found.version_id {
            return Ok(found.with_version(version_id));
        }
        // An unpinned agent's default version is read once per message, not
        // once per hop of its floor chain (#1942); a new message reads it
        // again, so a default changed since is seen (#1941).
        if let Some(version_id) = defaults.get(found.application_id) {
            return Ok(found.with_version(version_id));
        }
        let application: Value = self
            .send(
                Method::GET,
                &format!(
                    "/api/v2/elitea_core/application/prompt_lib/{project_id}/{}",
                    found.application_id
                ),
                None,
                &[],
            )
            .await?
            .into_ok()?;
        let version_id = default_version_of(&application).ok_or_else(|| {
            ApiError::local(
                "agent_not_in_conversation",
                "the next agent of this message has no version to run",
            )
        })?;
        defaults.keep(found.application_id, version_id);
        Ok(found.with_version(version_id))
    }

    /// The conversation's newest `limit` message groups, oldest first
    /// (`messages_limit`, the route `answering_participant` reads), and the
    /// tool steps of their answers: the transcript a desktop session is
    /// rebuilt from (`seed.rs`). The third value is the detail's
    /// `forked_from` (a rewind's branch summary rides on it); the fourth its
    /// `participants`, which name each answer's author (issue 1603).
    ///
    /// The tool steps come from the trace routes (`message_traces` lists them,
    /// `message_trace` gives a step's input and output); a deployment
    /// without them, or a step that cannot be read, leaves its call out and
    /// the turn keeps its messages. Only the newest
    /// [`crate::seed::SEED_TOOL_STEPS`] steps are fetched.
    ///
    /// # Errors
    ///
    /// The conversation cannot be read.
    pub async fn server_transcript(
        &self,
        project_id: ProjectId,
        conversation_uuid: &str,
        chat_id: Option<ConversationId>,
        limit: u32,
    ) -> Result<
        (
            Vec<Value>,
            std::collections::HashMap<MessageId, Vec<crate::seed::ToolStep>>,
            Option<Value>,
            Vec<Value>,
        ),
        ApiError,
    > {
        use futures::StreamExt as _;
        let detail: Value = self
            .send(
                Method::GET,
                &format!(
                    "/api/v2/elitea_core/conversation/prompt_lib/{project_id}/{}?messages_limit={limit}",
                    path_segment(conversation_uuid)?
                ),
                None,
                &[],
            )
            .await?
            .into_ok()?;
        let mut groups: Vec<Value> = detail
            .get("message_groups")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default();
        // The platform answers newest first; the ids say nothing about the order.
        groups.reverse();
        let mut steps = std::collections::HashMap::new();
        let forked_from = detail.get("forked_from").filter(|v| v.is_object()).cloned();
        let participants: Vec<Value> = detail
            .get("participants")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default();
        let chat = chat_id.or_else(|| ConversationId::from_field(&detail, "id"));
        let answers: Vec<MessageId> = groups
            .iter()
            .filter(|group| group.get("reply_to_id").is_some_and(|v| !v.is_null()))
            .filter_map(|group| MessageId::from_field(group, "id"))
            .collect();
        let (Some(chat), false) = (chat, answers.is_empty()) else {
            return Ok((groups, steps, forked_from, participants));
        };
        let ids = answers
            .iter()
            .map(MessageId::to_string)
            .collect::<Vec<_>>()
            .join(",");
        // The route answers oldest-first and clamps `limit` at its own page
        // (2000): one page is the OLDEST steps, so ask for the total and,
        // past one page, take the newest [`crate::seed::SEED_TOOL_STEPS`]
        // steps by offset.
        let base = format!(
            "/api/v2/elitea_core/message_traces/prompt_lib/{project_id}/{chat}?kind=tool_call&message_group_ids={ids}&include_total=true"
        );
        let listing = self
            .send(Method::GET, &format!("{base}&limit=2000"), None, &[])
            .await;
        let (rows, total): (Vec<Value>, Option<u64>) = match listing {
            Ok(answer) if (200..300).contains(&answer.status) => (
                answer
                    .body
                    .get("rows")
                    .and_then(Value::as_array)
                    .cloned()
                    .unwrap_or_default(),
                answer.body.get("total").and_then(Value::as_u64),
            ),
            Ok(_) | Err(_) => {
                log::warn!(
                    "the conversation's tool steps could not be listed; seeding messages only"
                );
                return Ok((groups, steps, forked_from, participants));
            }
        };
        let rows = if total.is_some_and(|total| total > rows.len() as u64) {
            let offset = total
                .unwrap()
                .saturating_sub(crate::seed::SEED_TOOL_STEPS as u64);
            match self
                .send(
                    Method::GET,
                    &format!(
                        "{base}&limit={}&offset={offset}",
                        crate::seed::SEED_TOOL_STEPS
                    ),
                    None,
                    &[],
                )
                .await
            {
                Ok(answer) if (200..300).contains(&answer.status) => answer
                    .body
                    .get("rows")
                    .and_then(Value::as_array)
                    .cloned()
                    .unwrap_or_default(),
                Ok(_) | Err(_) => {
                    log::warn!(
                        "the conversation's newest tool steps could not be listed; seeding with the older page"
                    );
                    rows
                }
            }
        } else {
            rows
        };
        // The newest steps only, fetched a few at a time.
        let skip = rows.len().saturating_sub(crate::seed::SEED_TOOL_STEPS);
        let wanted: Vec<(uuid::Uuid, MessageId)> = rows
            .iter()
            .skip(skip)
            .filter_map(|row| {
                Some((
                    crate::seed::step_id(row)?,
                    MessageId::from_field(row, "message_group_id")?,
                ))
            })
            .collect();
        let fetched: Vec<Option<crate::seed::ToolStep>> = futures::stream::iter(wanted)
            .map(|(step, group)| async move {
                let answer = self
                    .send(
                        Method::GET,
                        &format!(
                            "/api/v2/elitea_core/message_trace/prompt_lib/{project_id}/{step}?message_group_id={group}"
                        ),
                        None,
                        &[],
                    )
                    .await
                    .ok()?;
                if !(200..300).contains(&answer.status) {
                    return None;
                }
                crate::seed::ToolStep::from_trace(&answer.body)
            })
            .buffered(8)
            .collect()
            .await;
        for step in fetched.into_iter().flatten() {
            steps.entry(step.message_group_id).or_default().push(step);
        }
        Ok((groups, steps, forked_from, participants))
    }

    /// # Errors
    ///
    /// Refused (403 `local_work_disabled`, 409, 422 …) or failed.
    pub async fn start_turn(
        &self,
        project_id: ProjectId,
        conversation_id: &str,
        body: &Value,
    ) -> Result<LocalTurnStarted, ApiError> {
        self.send(
            Method::POST,
            &format!(
                "/api/v2/elitea_core/local_turn/prompt_lib/{project_id}/{}",
                path_segment(conversation_id)?
            ),
            Some(body),
            &[],
        )
        .await?
        .into_ok()
    }

    /// `uploadComputerScreenshot` (ADR-0047 decision 9, contract 1.41): one
    /// screenshot of a turn whose project opted in, as a run artifact. It
    /// answers the stored artifact's path.
    ///
    /// # Errors
    ///
    /// Refused (403 `computer_screenshot_upload_off` when the project does
    /// not opt in) or failed.
    pub async fn upload_screenshot(
        &self,
        project_id: ProjectId,
        execution_id: &str,
        body: &Value,
    ) -> Result<String, ApiError> {
        #[derive(Deserialize)]
        struct Stored {
            filepath: String,
        }
        let stored: Stored = self
            .send(
                Method::POST,
                &format!(
                    "/api/v2/elitea_core/local_turn_screenshot/prompt_lib/{project_id}/{}",
                    path_segment(execution_id)?
                ),
                Some(body),
                &[],
            )
            .await?
            .into_ok()?;
        Ok(stored.filepath)
    }

    /// `runBrief` (ADR-0045 decision 11): the chain's brief, written by
    /// Main's small model (up to ~20 s; a second call answers the stored
    /// brief).
    ///
    /// # Errors
    ///
    /// Refused (404 for a chain that is not the caller's) or failed.
    pub async fn run_brief(
        &self,
        project_id: ProjectId,
        chain_root_execution_id: &str,
        request: &str,
    ) -> Result<super::goal::BriefAnswer, ApiError> {
        self.send(
            Method::POST,
            &format!("/api/v2/elitea_core/run_brief/prompt_lib/{project_id}"),
            Some(&serde_json::json!({
                "chain_root_execution_id": chain_root_execution_id,
                "request": request,
            })),
            &[],
        )
        .await?
        .into_ok()
    }

    /// `runCheck` (ADR-0045 decision 11): Main's goal check of the chain's
    /// turn `execution_id` over the host's `transcript` excerpt.
    ///
    /// # Errors
    ///
    /// Refused (404 for a chain that is not the caller's) or failed.
    pub async fn run_check(
        &self,
        project_id: ProjectId,
        chain_root_execution_id: &str,
        execution_id: &str,
        transcript: &str,
    ) -> Result<super::goal::GoalCheck, ApiError> {
        self.send(
            Method::POST,
            &format!("/api/v2/elitea_core/run_check/prompt_lib/{project_id}"),
            Some(&serde_json::json!({
                "chain_root_execution_id": chain_root_execution_id,
                "execution_id": execution_id,
                "transcript": transcript,
            })),
            &[],
        )
        .await?
        .into_ok()
    }

    /// `body` is the commit's JSON, encoded (its `tool_calls` keys are in
    /// the model's call order, which the server keeps).
    ///
    /// # Errors
    ///
    /// Refused (409, 410 …) or failed.
    pub async fn commit_turn(
        &self,
        project_id: ProjectId,
        execution_id: &str,
        body: &[u8],
    ) -> Result<Value, ApiError> {
        self.send_bytes(
            Method::POST,
            &format!(
                "/api/v2/elitea_core/local_turn_commit/prompt_lib/{project_id}/{execution_id}"
            ),
            Some(body),
            &[],
        )
        .await?
        .into_ok()
    }

    /// `handLocalFloor` (ADR-0061 decision 3c, contract 1.68): the live
    /// turn `execution_id` hands the floor; `body` is the tool's checked
    /// arguments plus the message's consult pairs. The answer as Main wrote
    /// it (the model reads it) and its typed form.
    ///
    /// # Errors
    ///
    /// Refused (409 `local_turn_not_live`, `floor_turn_superseded`,
    /// `floor_turn_refused` …) or failed.
    pub async fn hand_local_floor(
        &self,
        project_id: ProjectId,
        execution_id: &str,
        body: &Value,
    ) -> Result<(Value, HandFloorAnswer), ApiError> {
        let raw: Value = self
            .send(
                Method::POST,
                &format!(
                    "/api/v2/elitea_core/local_turn_hand_floor/prompt_lib/{project_id}/{}",
                    path_segment(execution_id)?
                ),
                Some(body),
                &[],
            )
            .await?
            .into_ok()?;
        let typed = serde_json::from_value(raw.clone()).map_err(|_| {
            ApiError::local(
                "invalid_response",
                "the platform's answer did not have the expected shape",
            )
        })?;
        Ok((raw, typed))
    }

    /// `skipLocalFloorHands` (ADR-0061 decision 2c): the person stopped or
    /// skipped the queued hand-offs `hand_ids` of the message `question_id`.
    ///
    /// # Errors
    ///
    /// Refused or failed.
    pub async fn skip_local_floor_hands(
        &self,
        project_id: ProjectId,
        question_id: &str,
        hand_ids: &[String],
        code: &str,
    ) -> Result<Value, ApiError> {
        self.send(
            Method::POST,
            &format!(
                "/api/v2/elitea_core/local_turn_hand_floor_skip/prompt_lib/{project_id}/{}",
                path_segment(question_id)?
            ),
            Some(&serde_json::json!({ "hand_ids": hand_ids, "code": code })),
            &[],
        )
        .await?
        .into_ok()
    }

    /// A project skill as the person may read it (`getSkill`: its `base`
    /// version's `name` and `instructions`), for a skill picked in the "/"
    /// menu that the agent's version does not carry.
    ///
    /// # Errors
    ///
    /// Refused (`403`, `404`) or failed.
    pub async fn project_skill(
        &self,
        project_id: ProjectId,
        skill_id: SkillId,
    ) -> Result<Value, ApiError> {
        self.send(
            Method::GET,
            &format!("/api/v2/elitea_core/skill/prompt_lib/{project_id}/{skill_id}"),
            None,
            &[],
        )
        .await?
        .into_ok()
    }

    /// Whether the project does not trust the text of a project skill
    /// (`GET /api/v2/elitea_core/skill_trust/prompt_lib/{project}/{skill}`,
    /// ADR-0051 amendment 1, A1.6): a skill written in another project
    /// whose current text the project has not trusted. A skill of the
    /// project's own is trusted (`not_required`). An answer that cannot be
    /// read is untrusted: the restrictive framing wins over a guess.
    pub async fn project_skill_untrusted(&self, project_id: ProjectId, skill_id: SkillId) -> bool {
        let status: Result<Value, ApiError> = self
            .send(
                Method::GET,
                &format!("/api/v2/elitea_core/skill_trust/prompt_lib/{project_id}/{skill_id}"),
                None,
                &[],
            )
            .await
            .and_then(Answer::into_ok);
        !status.is_ok_and(|status| {
            matches!(
                status.get("state").and_then(Value::as_str),
                Some("trusted" | "not_required")
            )
        })
    }

    /// The signed-in user's id (`GET /api/v2/social/author`): with the
    /// origin, whose thread history is whose (`history.rs`).
    ///
    /// # Errors
    ///
    /// Refused or failed, or the answer carries no GUID as `id`.
    pub async fn current_user_id(&self) -> Result<UserId, ApiError> {
        let author: Value = self
            .send(Method::GET, "/api/v2/social/author", None, &[])
            .await?
            .into_ok()?;
        author_id(&author)
    }

    /// One remote toolkit call attempt; the caller reads the status.
    ///
    /// # Errors
    ///
    /// No answer arrived.
    pub async fn remote_toolkit_call(
        &self,
        project_id: ProjectId,
        toolkit_id: Option<ToolkitId>,
        idempotency_key: &str,
        body: &Value,
    ) -> Result<Answer, ApiError> {
        // A platform MCP server is no saved toolkit: its route names no toolkit id.
        let target = toolkit_id.map_or_else(|| "platform_mcp".to_owned(), |id| id.to_string());
        self.send(
            Method::POST,
            &format!("/api/v2/elitea_core/remote_toolkit_call/prompt_lib/{project_id}/{target}"),
            Some(body),
            &[("Idempotency-Key", idempotency_key)],
        )
        .await
    }

    /// `startLocalChildTurn` (#1239): a nested agent of the turn's agent,
    /// started as a cloud child turn under the live turn `execution_id`.
    ///
    /// # Errors
    ///
    /// No answer arrived, or an id is not a path segment.
    pub async fn child_turn_start(
        &self,
        project_id: ProjectId,
        execution_id: &str,
        body: &Value,
    ) -> Result<Answer, ApiError> {
        let execution = path_segment(execution_id)?;
        self.send(
            Method::POST,
            &format!("/api/v2/elitea_core/local_child_turn/prompt_lib/{project_id}/{execution}"),
            Some(body),
            &[],
        )
        .await
    }

    /// `readLocalChildTurn` (#1239): the child's state.
    ///
    /// # Errors
    ///
    /// No answer arrived, or an id is not a path segment.
    pub async fn child_turn_read(
        &self,
        project_id: ProjectId,
        execution_id: &str,
        child_execution_id: &str,
    ) -> Result<Answer, ApiError> {
        let execution = path_segment(execution_id)?;
        let child = path_segment(child_execution_id)?;
        self.send(
            Method::GET,
            &format!(
                "/api/v2/elitea_core/local_child_turn/prompt_lib/{project_id}/{execution}/{child}"
            ),
            None,
            &[],
        )
        .await
    }

    /// `continueChatExecution` (`agent.continue.hitl.v1`) on a child's
    /// conversation: the person's decision on its pause.
    ///
    /// # Errors
    ///
    /// No answer arrived, or an id is not a path segment.
    pub async fn child_turn_decide(
        &self,
        project_id: ProjectId,
        conversation_uuid: &str,
        body: &Value,
    ) -> Result<Answer, ApiError> {
        let conversation = path_segment(conversation_uuid)?;
        self.send(
            Method::POST,
            &format!(
                "/api/v2/elitea_core/continue_predict/prompt_lib/{project_id}/{conversation}?execution_contract=agent.continue.hitl.v1"
            ),
            Some(body),
            &[],
        )
        .await
    }

    /// `cancelChatExecution` on a child's answer: stops the child.
    ///
    /// # Errors
    ///
    /// No answer arrived, or an id is not a path segment.
    pub async fn child_turn_cancel(
        &self,
        project_id: ProjectId,
        response_message_id: &str,
    ) -> Result<Answer, ApiError> {
        let response = path_segment(response_message_id)?;
        self.send(
            Method::DELETE,
            &format!("/api/v2/elitea_core/task/prompt_lib/{project_id}/{response}"),
            None,
            &[],
        )
        .await
    }
}

/// Percent-encode one path segment (a conversation id is a GUID or a
/// conversation UUID, but nothing the webview sends is trusted to be either).
///
/// Percent-encoding leaves `.` alone, and a URL parser resolves a `.` or
/// `..` segment (WHATWG also treats `%2e` as a dot), so those and the empty
/// segment are refused rather than encoded.
fn path_segment(value: &str) -> Result<String, ApiError> {
    if matches!(value, "" | "." | "..") {
        return Err(ApiError::local(
            "invalid_request",
            "conversation_id must be the conversation's id or UUID",
        ));
    }
    Ok(url::form_urlencoded::byte_serialize(value.as_bytes())
        .collect::<String>()
        .replace('+', "%20"))
}

/// The participant that answers as `application_id` on `version_id`.
///
/// The platform's `local_turn` start accepts any application participant of
/// the conversation (it does not look at versions); the version rule is the
/// conversation's own: a participant pinned to a version
/// (`entity_settings.version_id`) answers on that version only, an unpinned
/// one answers on whichever version is asked for. A participant pinned to
/// the requested version wins over an unpinned one; only when every entry of
/// the agent is pinned to another version is the turn refused.
/// Who answers a local turn, and in which conversation.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AnsweringParticipant {
    pub id: ParticipantId,
    /// The application the participant names: another participant row of
    /// the same application is still the same agent (issue 1603).
    pub application_id: ApplicationId,
    /// Lowercase canonical form, the only one the local turn route accepts.
    pub conversation_uuid: String,
    /// The conversation's chat id, a GUID (the traces routes take it).
    pub chat_id: Option<ConversationId>,
    /// How many message groups the conversation holds (`message_count`):
    /// what a desktop session compares its cursor with. A number, or a
    /// numeric string.
    pub message_count: Option<i64>,
    /// How many agent (`application`) participants the conversation holds:
    /// with two or more, each agent keeps a session of its own and reads
    /// the thread as its own reader (ADR-0050 decision 7f).
    pub agents: usize,
    /// The participant's mapping says it runs in the cloud
    /// (`entity_settings.executor: cloud`, ADR-0050 decision 7f).
    pub cloud: bool,
    /// The turn's commit adds only an answer (a later agent of a routed
    /// message), not a question and an answer: what the session's cursor
    /// moves by.
    pub answer_only: bool,
}

fn executor_of(detail: &Value, participant_id: ParticipantId) -> Option<&str> {
    participants_of(detail)
        .iter()
        .find(|participant| ParticipantId::from_field(participant, "id") == Some(participant_id))
        .and_then(|participant| participant.get("entity_settings"))
        .and_then(|settings| settings.get("executor"))
        .and_then(Value::as_str)
}

fn participants_of(detail: &Value) -> &[Value] {
    detail
        .get("participants")
        .and_then(Value::as_array)
        .map_or(&[][..], Vec::as_slice)
}

fn agent_count(detail: &Value) -> usize {
    participants_of(detail)
        .iter()
        .filter(|participant| {
            participant.get("entity_name").and_then(Value::as_str) == Some("application")
        })
        .count()
}

/// An agent participant found in a conversation: its pin is read, not yet resolved.
struct FoundTarget {
    participant_id: ParticipantId,
    application_id: ApplicationId,
    /// The version the participant is pinned to; `None` for an unpinned one, which answers on
    /// its agent's default version.
    version_id: Option<ApplicationVersionId>,
    cloud: bool,
}

impl FoundTarget {
    fn with_version(&self, version_id: ApplicationVersionId) -> FloorTarget {
        FloorTarget {
            participant_id: self.participant_id,
            application_id: self.application_id,
            version_id,
            cloud: self.cloud,
        }
    }
}

/// The agent participant `participant_id` of the conversation, and the version it is pinned
/// to. An unpinned one (no `version_id`, or `null`) has none: its agent's default version is
/// read next.
fn floor_target_in(detail: &Value, participant_id: ParticipantId) -> Result<FoundTarget, ApiError> {
    participants_of(detail)
        .iter()
        .filter(|participant| {
            participant.get("entity_name").and_then(Value::as_str) == Some("application")
        })
        .find(|participant| ParticipantId::from_field(participant, "id") == Some(participant_id))
        .and_then(|participant| {
            let application_id = participant
                .get("entity_meta")
                .and_then(|meta| ApplicationId::from_field(meta, "id"))?;
            let pin = participant
                .get("entity_settings")
                .and_then(|settings| settings.get("version_id"))
                .filter(|value| !value.is_null());
            // A pin this client cannot read (an old number) is not a version to run.
            let version_id = match pin {
                Some(pin) => Some(ApplicationVersionId::from_value(pin)?),
                None => None,
            };
            Some(FoundTarget {
                participant_id,
                application_id,
                version_id,
                cloud: executor_of(detail, participant_id) == Some(EXECUTOR_CLOUD),
            })
        })
        .ok_or_else(|| {
            ApiError::local(
                "agent_not_in_conversation",
                "the next agent of this message is not an agent of the conversation",
            )
        })
}

/// An agent's default version, as its detail (`GET application`) names it:
/// `meta.default_version_id`, else the one named `base`, else its first: the
/// one rule of the web app's `selectDefaultVersion` and the platform's
/// `GET application` (issue 1941). `is_default` is not read: the platform
/// derives it from `meta.default_version_id`, and a flag that disagreed
/// would make the desktop run another version than the editor shows.
fn default_version_of(application: &Value) -> Option<ApplicationVersionId> {
    let versions = application.get("versions").and_then(Value::as_array)?;
    let id_of = |version: &Value| ApplicationVersionId::from_field(version, "id");
    let meta_default = application
        .get("meta")
        .and_then(|meta| ApplicationVersionId::from_field(meta, "default_version_id"));
    meta_default
        .and_then(|wanted| versions.iter().filter_map(id_of).find(|id| *id == wanted))
        .or_else(|| {
            versions
                .iter()
                .find(|version| version.get("name").and_then(Value::as_str) == Some("base"))
                .and_then(id_of)
        })
        .or_else(|| versions.iter().find_map(id_of))
}

fn conversation_uuid(detail: &Value) -> Result<String, ApiError> {
    detail
        .get("uuid")
        .and_then(Value::as_str)
        .and_then(|raw| uuid::Uuid::parse_str(raw).ok())
        .map(|parsed| parsed.hyphenated().to_string())
        .ok_or_else(|| {
            ApiError::local(
                "conversation_without_uuid",
                "the platform did not return this conversation's UUID",
            )
        })
}

fn number_of(value: Option<&Value>) -> Option<i64> {
    match value? {
        Value::Number(n) => n.as_i64(),
        Value::String(text) => text.parse().ok(),
        _ => None,
    }
}

fn author_id(author: &Value) -> Result<UserId, ApiError> {
    UserId::from_field(author, "id").ok_or_else(|| {
        ApiError::local(
            "invalid_response",
            "the platform did not say who is signed in",
        )
    })
}

/// Whether `participant_id` is an agent participant of the conversation on
/// `application_id` that answers on `version_id`: pinned to it, or unpinned.
fn named_participant(
    detail: &Value,
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
    participant_id: ParticipantId,
) -> bool {
    participants_of(detail).iter().any(|participant| {
        ParticipantId::from_field(participant, "id") == Some(participant_id)
            && participant.get("entity_name").and_then(Value::as_str) == Some("application")
            && participant
                .get("entity_meta")
                .and_then(|meta| ApplicationId::from_field(meta, "id"))
                == Some(application_id)
            && participant
                .get("entity_settings")
                .and_then(|settings| settings.get("version_id"))
                .filter(|value| !value.is_null())
                .is_none_or(|pinned| ApplicationVersionId::from_value(pinned) == Some(version_id))
    })
}

fn participant_for(
    detail: &Value,
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
) -> Result<ParticipantId, ApiError> {
    let participants = participants_of(detail);
    let mut unpinned = None;
    let mut other_versions: Vec<ApplicationVersionId> = Vec::new();
    for participant in participants {
        let kind = participant.get("entity_name").and_then(Value::as_str);
        let entity = participant
            .get("entity_meta")
            .and_then(|meta| ApplicationId::from_field(meta, "id"));
        if kind != Some("application") || entity != Some(application_id) {
            continue;
        }
        let Some(id) = ParticipantId::from_field(participant, "id") else {
            continue;
        };
        let pinned = participant
            .get("entity_settings")
            .and_then(|settings| settings.get("version_id"))
            .filter(|value| !value.is_null())
            .map(|value| ApplicationVersionId::from_value(value).ok_or(()));
        match pinned {
            Some(Ok(pinned)) if pinned == version_id => return Ok(id),
            Some(Ok(pinned)) => {
                if !other_versions.contains(&pinned) {
                    other_versions.push(pinned);
                }
            }
            // No pin: answers on the version asked for.
            None => {
                unpinned.get_or_insert(id);
            }
            // A pin this client cannot read is not a match.
            Some(Err(())) => {}
        }
    }
    if let Some(id) = unpinned {
        return Ok(id);
    }
    Err(match other_versions.as_slice() {
        [] => ApiError::local(
            "agent_not_in_conversation",
            "the agent is not a participant of this conversation",
        ),
        [pinned] => ApiError::local(
            "agent_version_mismatch",
            format!(
                "this conversation runs version {pinned} of the agent, not version {version_id}; switch the version in the conversation first"
            ),
        ),
        pinned => ApiError::local(
            "agent_version_mismatch",
            format!(
                "this conversation runs versions {} of the agent, not version {version_id}; switch the version in the conversation first",
                pinned
                    .iter()
                    .map(ToString::to_string)
                    .collect::<Vec<_>>()
                    .join(", ")
            ),
        ),
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testutil::{guid, guid_text};
    use serde_json::json;

    struct Fixed(String);

    #[async_trait]
    impl Credentials for Fixed {
        async fn bearer(&self) -> Result<Bearer, ApiError> {
            Ok(Bearer {
                origin: self.0.clone(),
                token: "elnat_test_token".into(),
            })
        }

        async fn refreshed(&self) -> Result<Bearer, ApiError> {
            self.bearer().await
        }

        fn identity(&self) -> Option<String> {
            Some(self.0.clone())
        }
    }

    /// ADR-0058 E8.13b: the answer keeps `X-Elitea-Support-Ref`, and the
    /// error of a failed answer carries it, even when the body is not JSON.
    #[tokio::test]
    async fn a_failed_answer_keeps_its_support_reference() {
        let server = crate::testutil::serve(|req| {
            let mut res = if req.path.starts_with("/plain") {
                crate::testutil::Res {
                    status: 502,
                    headers: vec![("Content-Type", "text/plain".into())],
                    body: "bad gateway".into(),
                    raw: Vec::new(),
                }
            } else {
                crate::testutil::Res::json(
                    403,
                    &json!({"error": "local_work_disabled", "message": "off"}),
                )
            };
            res.headers
                .push(("X-Elitea-Support-Ref", "sr-0123456789abcdef".into()));
            res
        })
        .await;
        let api = PlatformApi::new(std::sync::Arc::new(Fixed(server.origin.clone())), "0.1.0")
            .expect("client");
        let answer = api.send(Method::GET, "/json", None, &[]).await.unwrap();
        assert_eq!(answer.support_ref.as_deref(), Some("sr-0123456789abcdef"));
        let error = answer.error();
        assert_eq!(error.code, "local_work_disabled");
        assert_eq!(error.support_ref.as_deref(), Some("sr-0123456789abcdef"));
        let plain = api.send(Method::GET, "/plain", None, &[]).await.unwrap();
        assert_eq!(plain.error().code, "http_502");
        assert_eq!(
            plain.error().support_ref.as_deref(),
            Some("sr-0123456789abcdef")
        );
    }

    /// Without the header the body's `support_ref` is used; a value that is
    /// not a plain identifier is dropped; a local failure has none.
    #[test]
    fn the_body_reference_is_the_fallback_and_only_plain_values_are_kept() {
        let body = Answer::new(
            500,
            json!({"error": "internal", "support_ref": "sr-body-1"}),
            None,
        );
        assert_eq!(body.error().support_ref.as_deref(), Some("sr-body-1"));
        let header = Answer::new(500, json!({"support_ref": "sr-body-1"}), None)
            .with_support_ref(Some("sr-header-1".into()));
        assert_eq!(header.error().support_ref.as_deref(), Some("sr-header-1"));
        let forged = Answer::new(500, json!({"support_ref": "<b>call me</b>"}), None);
        assert_eq!(forged.error().support_ref, None);
        assert_eq!(safe_support_ref(&"a".repeat(129)), None);
        assert_eq!(safe_support_ref("  sr-1  ").as_deref(), Some("sr-1"));
        assert_eq!(safe_support_ref(""), None);
        assert_eq!(ApiError::local("network", "offline").support_ref, None);
    }

    /// Grants turned off: the refusal has its own code, so the UI does not
    /// read the message to hide the control.
    #[test]
    fn a_grant_refused_because_grants_are_off_has_its_own_code() {
        let answer = Answer::new(
            422,
            json!({"error": "unattended_grant_refused", "reason": "disabled", "field": "unattended"}),
            None,
        );
        let error = answer.error();
        assert_eq!(error.code, super::super::unattended::GRANTS_OFF);
        assert_eq!(
            error.message,
            "Unattended runs are turned off on this platform."
        );
    }

    /// The platform owns the chain maximums: its 422 reads well.
    #[test]
    fn a_refused_grant_names_the_limit() {
        let answer = Answer::new(
            422,
            json!({"error": "unattended_grant_refused", "reason": "over_maximum",
                "field": "chain.deadline_seconds", "message": "The unattended grant was refused: over_maximum."}),
            None,
        );
        let error = answer.error();
        assert_eq!(error.code, "unattended_grant_refused");
        assert!(
            error
                .message
                .starts_with("The unattended run's deadline is higher than the platform allows."),
            "{}",
            error.message
        );
    }

    #[test]
    fn the_signed_in_user_is_the_authors_id() {
        assert_eq!(
            author_id(&json!({"id": guid_text(3), "name": "Me"})).unwrap(),
            guid(3)
        );
        for bad in [
            json!({}),
            json!({"id": guid_text(0)}),
            json!({"id": 17}),
            json!({"id": "17"}),
            json!({"id": "me"}),
            json!(null),
        ] {
            assert_eq!(author_id(&bad).unwrap_err().code, "invalid_response");
        }
    }

    #[test]
    fn the_conversation_uuid_comes_from_the_detail_in_canonical_form() {
        let detail = json!({"id": guid_text(42), "uuid": "9F1C2B3A-1111-4222-8333-444455556666"});
        assert_eq!(
            conversation_uuid(&detail).unwrap(),
            "9f1c2b3a-1111-4222-8333-444455556666"
        );
        for missing in [
            json!({"id": guid_text(42)}),
            json!({"uuid": null}),
            json!({"uuid": "42"}),
        ] {
            assert_eq!(
                conversation_uuid(&missing).unwrap_err().code,
                "conversation_without_uuid"
            );
        }
    }

    #[test]
    fn the_answering_participant_is_the_agent_on_the_requested_version() {
        let detail = json!({"participants": [
            {"id": guid_text(1), "entity_name": "user", "entity_meta": {"id": guid_text(7)}},
            {"id": guid_text(2), "entity_name": "application", "entity_meta": {"id": guid_text(5)}, "entity_settings": {"version_id": guid_text(9)}},
            {"id": guid_text(3), "entity_name": "application", "entity_meta": {"id": guid_text(6)}, "entity_settings": {"version_id": guid_text(10)}}
        ]});
        assert_eq!(participant_for(&detail, guid(6), guid(10)), Ok(guid(3)));
        assert_eq!(
            participant_for(&detail, guid(5), guid(10))
                .unwrap_err()
                .code,
            "agent_version_mismatch"
        );
        assert_eq!(
            participant_for(&detail, guid(8), guid(1)).unwrap_err().code,
            "agent_not_in_conversation"
        );
    }

    #[test]
    fn an_unpinned_participant_answers_on_the_requested_version() {
        // No entity_settings, an empty one, and an explicit null: all unpinned.
        for settings in [json!(null), json!({}), json!({"version_id": null})] {
            let mut entry = json!({"id": guid_text(4), "entity_name": "application", "entity_meta": {"id": guid_text(5)}});
            if !settings.is_null() {
                entry["entity_settings"] = settings;
            }
            let detail = json!({"participants": [entry]});
            assert_eq!(participant_for(&detail, guid(5), guid(9)), Ok(guid(4)));
        }
    }

    #[test]
    fn a_pinned_match_wins_and_a_later_unpinned_entry_does_not_hide_a_mismatch() {
        let detail = json!({"participants": [
            {"id": guid_text(2), "entity_name": "application", "entity_meta": {"id": guid_text(5)}},
            {"id": guid_text(3), "entity_name": "application", "entity_meta": {"id": guid_text(5)}, "entity_settings": {"version_id": guid_text(9)}}
        ]});
        assert_eq!(participant_for(&detail, guid(5), guid(9)), Ok(guid(3)));
        assert_eq!(participant_for(&detail, guid(5), guid(10)), Ok(guid(2)));

        // Pinned elsewhere, then an entry of another agent with no pin: the
        // mismatch is still reported, with the version the agent runs.
        let detail = json!({"participants": [
            {"id": guid_text(2), "entity_name": "application", "entity_meta": {"id": guid_text(5)}, "entity_settings": {"version_id": guid_text(7)}},
            {"id": guid_text(3), "entity_name": "application", "entity_meta": {"id": guid_text(6)}}
        ]});
        let error = participant_for(&detail, guid(5), guid(9)).unwrap_err();
        assert_eq!(error.code, "agent_version_mismatch");
        assert!(
            error.message.contains(&format!("version {}", guid_text(7))),
            "{}",
            error.message
        );

        // Two entries pinned to two other versions: both are named.
        let detail = json!({"participants": [
            {"id": guid_text(2), "entity_name": "application", "entity_meta": {"id": guid_text(5)}, "entity_settings": {"version_id": guid_text(7)}},
            {"id": guid_text(3), "entity_name": "application", "entity_meta": {"id": guid_text(5)}, "entity_settings": {"version_id": guid_text(8)}}
        ]});
        let error = participant_for(&detail, guid(5), guid(9)).unwrap_err();
        assert_eq!(error.code, "agent_version_mismatch");
        assert!(
            error
                .message
                .contains(&format!("versions {}, {}", guid_text(7), guid_text(8))),
            "{}",
            error.message
        );
    }

    /// Two participants of one agent version, or an unpinned one listed
    /// first: the participant the turn names answers (#1927), only when it
    /// is one of that agent version.
    #[test]
    fn a_named_participant_of_the_agent_version_answers() {
        let detail = json!({"participants": [
            {"id": guid_text(1), "entity_name": "user", "entity_meta": {"id": guid_text(7)}},
            {"id": guid_text(2), "entity_name": "application", "entity_meta": {"id": guid_text(5)}},
            {"id": guid_text(3), "entity_name": "application", "entity_meta": {"id": guid_text(5)}, "entity_settings": {"version_id": guid_text(9)}},
            {"id": guid_text(4), "entity_name": "application", "entity_meta": {"id": guid_text(5)}, "entity_settings": {"version_id": guid_text(9)}},
            {"id": guid_text(5), "entity_name": "application", "entity_meta": {"id": guid_text(6)}, "entity_settings": {"version_id": guid_text(9)}}
        ]});
        assert_eq!(participant_for(&detail, guid(5), guid(9)), Ok(guid(3)));
        assert!(named_participant(&detail, guid(5), guid(9), guid(4)));
        assert!(named_participant(&detail, guid(5), guid(9), guid(2)));
        // Another agent, another version, or no agent at all.
        assert!(!named_participant(&detail, guid(5), guid(9), guid(5)));
        assert!(!named_participant(&detail, guid(5), guid(10), guid(4)));
        assert!(!named_participant(&detail, guid(5), guid(9), guid(1)));
        assert!(!named_participant(&detail, guid(5), guid(9), guid(99)));
    }

    /// A later agent pinned to no version runs its agent's default version
    /// (#1926); a pin this client cannot read is not one.
    #[test]
    fn an_unpinned_next_agent_runs_its_default_version() {
        let detail = json!({"participants": [
            {"id": guid_text(2), "entity_name": "application", "entity_meta": {"id": guid_text(5)}, "entity_settings": {"version_id": guid_text(9)}},
            {"id": guid_text(3), "entity_name": "application", "entity_meta": {"id": guid_text(6)}, "entity_settings": {"executor": "cloud"}},
            {"id": guid_text(4), "entity_name": "application", "entity_meta": {"id": guid_text(7)}, "entity_settings": {"version_id": "x"}}
        ]});
        let pinned = floor_target_in(&detail, guid(2)).unwrap();
        assert_eq!(
            (pinned.application_id, pinned.version_id),
            (guid(5), Some(guid(9)))
        );
        let unpinned = floor_target_in(&detail, guid(3)).unwrap();
        assert!(unpinned.version_id.is_none() && unpinned.cloud);
        assert_eq!(unpinned.application_id, guid(6));
        assert!(floor_target_in(&detail, guid(4)).is_err());
        assert!(floor_target_in(&detail, guid(99)).is_err());

        let versions = json!([
            {"id": guid_text(10), "name": "base"},
            {"id": guid_text(11), "name": "v2"},
            {"id": guid_text(12), "name": "v3"}
        ]);
        // A flag that disagrees with `meta.default_version_id` is not the
        // rule (issue 1941): the editor shows the meta's version.
        let marked = json!({
            "meta": {"default_version_id": guid_text(10)},
            "versions": [{"id": guid_text(10), "name": "base"}, {"id": guid_text(11), "name": "v2", "is_default": true}]
        });
        assert_eq!(default_version_of(&marked), Some(guid(10)));
        let flag_only = json!({"versions": [{"id": guid_text(10), "name": "base"}, {"id": guid_text(11), "name": "v2", "is_default": true}]});
        assert_eq!(default_version_of(&flag_only), Some(guid(10)));
        let meta = json!({"meta": {"default_version_id": guid_text(12)}, "versions": versions});
        assert_eq!(default_version_of(&meta), Some(guid(12)));
        assert_eq!(
            default_version_of(&json!({"versions": versions})),
            Some(guid(10))
        );
        assert_eq!(
            default_version_of(&json!({"versions": [{"id": guid_text(13), "name": "v1"}]})),
            Some(guid(13))
        );
        // An id of an older version of the app (a number) is no version to run.
        assert_eq!(
            default_version_of(&json!({"versions": [{"id": 13, "name": "v1"}]})),
            None
        );
        assert_eq!(default_version_of(&json!({"versions": []})), None);
    }

    /// A pin that is an old number is not a version to run (ADR-0068): never matched, never
    /// sent, and nothing fails.
    #[test]
    fn an_old_number_in_a_participant_is_not_an_id() {
        let detail = json!({"participants": [
            {"id": guid_text(2), "entity_name": "application", "entity_meta": {"id": 5}},
            {"id": guid_text(3), "entity_name": "application", "entity_meta": {"id": guid_text(5)}, "entity_settings": {"version_id": 9}}
        ]});
        assert_eq!(
            participant_for(&detail, guid(5), guid(9)).unwrap_err().code,
            "agent_not_in_conversation"
        );
        assert!(!named_participant(&detail, guid(5), guid(9), guid(3)));
        assert!(floor_target_in(&detail, guid(2)).is_err());
        assert!(floor_target_in(&detail, guid(3)).is_err());
    }

    #[test]
    fn a_chat_id_is_read_from_the_detail_as_a_guid_only() {
        assert_eq!(
            ConversationId::from_field(&json!({"id": guid_text(42)}), "id"),
            Some(guid(42))
        );
        assert_eq!(
            ConversationId::from_field(&json!({"id": guid_text(42)}), "id"),
            None
        );
        assert_eq!(ConversationId::from_field(&json!({"id": "42"}), "id"), None);
    }

    #[test]
    fn a_path_segment_cannot_escape_its_route() {
        // A separator or query is encoded, so the value stays one segment.
        assert_eq!(path_segment("../x?y").unwrap(), "..%2Fx%3Fy");
        assert_eq!(path_segment("%2e%2e").unwrap(), "%252e%252e");
        assert_eq!(path_segment("6f1c2d4e-8a7b").unwrap(), "6f1c2d4e-8a7b");
        // A dot segment would be resolved away by the URL parser: refused.
        for dots in ["", ".", ".."] {
            assert_eq!(path_segment(dots).unwrap_err().code, "invalid_request");
        }
        let base = url::Url::parse(
            "https://x/api/v2/conversation/prompt_lib/00000000-0000-0000-0000-000000000001/",
        )
        .unwrap();
        let joined = base.join(&path_segment("../x?y").unwrap()).unwrap();
        assert_eq!(
            joined.path(),
            "/api/v2/conversation/prompt_lib/00000000-0000-0000-0000-000000000001/..%2Fx%3Fy"
        );
    }

    #[test]
    fn a_bearer_never_prints_its_token() {
        let bearer = Bearer {
            origin: "https://x".into(),
            token: "elnat_secret".into(),
        };
        assert!(!format!("{bearer:?}").contains("elnat_secret"));
    }
}
