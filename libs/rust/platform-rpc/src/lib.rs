//! The clients of two services on elitea-main's platform gRPC listener
//! (`ELITEA_RUNTIME_PLATFORM_ADDRESS`, `:9446`, #1359 U5):
//!
//! * [`artifacts`]: `elitea.runtime.v1.ArtifactObjectService`, the project
//!   artifact store the worker's Office host and indexing source, the
//!   engines' artifact-folder ingest and the sub-application host reach. It
//!   replaced their HTTP calls to `/api/v2/artifacts/...`.
//! * [`internal_tools`]: `elitea.runtime.v1.InternalToolService`, the
//!   platform's internal MCP tool categories the worker calls. It replaced
//!   the worker's MCP streamable-HTTP client to `/app/{project}/mcp/{scope}`.
//!   [`provider_tools`] adds its provider bridge (#3992): the tools of a saved
//!   provider toolkit, run as the caller through the provider's facade.
//!
//! The crate opens no connection. The caller builds the mutual-TLS
//! [`tonic::transport::Channel`] to the platform listener with its own
//! crypto provider and client certificate (the same channel its
//! `elitea.llm.v1.ModelService` calls use) and passes it in.
//!
//! A refusal elitea-main decides (a bad bearer, a missing permission, an
//! unknown object) arrives as a gRPC status carrying the refusal itself in a
//! `-bin` trailer, with the HTTP status the route answered, so a caller
//! classifies it exactly as it classified the HTTP answer. A status without
//! that trailer is the hop failing. This mirrors `elitea-model-rpc`.
//!
//! Cancellation is dropping the call or its stream: the RPC is reset and
//! elitea-main cancels the request it serves.

use tonic::metadata::{AsciiMetadataValue, MetadataValue};
use zeroize::Zeroizing;

/// The generated `elitea.runtime.v1` bindings of the two services.
#[allow(clippy::all, clippy::pedantic, missing_docs)]
pub mod pb {
    tonic::include_proto!("elitea.runtime.v1");
}

pub mod artifacts;
pub mod internal_tools;
pub mod provider_tools;

#[cfg(feature = "testing")]
pub mod testing;

/// One gRPC message on the platform listener, either way (its own cap).
pub const MAX_MESSAGE_BYTES: usize = 16 * 1024 * 1024;

/// The gRPC code a refusal's HTTP status maps to (elitea-main's
/// `modelgrpc.CodeForHTTPStatus`, which both services share).
#[must_use]
pub fn code_for_http_status(status: u16) -> tonic::Code {
    match status {
        400 | 413 | 422 => tonic::Code::InvalidArgument,
        401 => tonic::Code::Unauthenticated,
        402 | 429 => tonic::Code::ResourceExhausted,
        403 => tonic::Code::PermissionDenied,
        404 => tonic::Code::NotFound,
        408 | 504 => tonic::Code::DeadlineExceeded,
        409 => tonic::Code::Aborted,
        501 => tonic::Code::Unimplemented,
        502 | 503 => tonic::Code::Unavailable,
        500..=599 => tonic::Code::Internal,
        _ => tonic::Code::FailedPrecondition,
    }
}

/// The credential a call is made under, sent as `authorization: Bearer <t>`
/// metadata (sensitive: never logged by tonic). `Debug` never shows it.
#[derive(Clone)]
pub struct Bearer(Zeroizing<String>);

impl Bearer {
    /// `token` (without the `Bearer ` scheme), or `None` when it is empty or
    /// cannot travel as metadata.
    #[must_use]
    pub fn new(token: &str) -> Option<Self> {
        let token = token.trim();
        (!token.is_empty() && token.bytes().all(|byte| (0x21..=0x7e).contains(&byte)))
            .then(|| Self(Zeroizing::new(token.to_owned())))
    }

    /// The token, for a caller that must compare it (never log it).
    #[must_use]
    pub fn expose(&self) -> &str {
        &self.0
    }

    fn metadata(&self) -> Option<AsciiMetadataValue> {
        let mut value = MetadataValue::try_from(format!("Bearer {}", self.0.as_str())).ok()?;
        value.set_sensitive(true);
        Some(value)
    }

    /// `message` as a request carrying this bearer.
    pub(crate) fn request<T>(&self, message: T) -> tonic::Request<T> {
        let mut request = tonic::Request::new(message);
        if let Some(value) = self.metadata() {
            request.metadata_mut().insert("authorization", value);
        }
        request
    }
}

/// The metadata header carrying a signed `eio1.` internal OBO run token
/// alongside mTLS on `elitea.runtime.v1.InternalToolService`.
pub const INTERNAL_OBO_METADATA_HEADER: &str = "x-elitea-internal-obo";

/// Maximum accepted byte length for an `eio1.` internal OBO token.
pub const MAX_INTERNAL_OBO_TOKEN_BYTES: usize = 4096;

/// The metadata key carrying the admin assistant's grant credential
/// (ADR-0064 section 4) beside the run's own credentials, on
/// `ListAdminTools` and `CallAdminTool` only. The run token and the internal
/// OBO token gain no claim for it.
pub const ADMIN_GRANT_METADATA_KEY: &str = "x-elitea-admin-grant";

/// The prefix of an admin assistant grant credential.
const ADMIN_GRANT_PREFIX: &str = "eag1.";

/// Maximum accepted byte length of a grant credential.
pub const MAX_ADMIN_GRANT_BYTES: usize = 128;

/// Scrub any raw `eio1.` internal OBO token or `eag1.` admin grant occurrence
/// from log lines, errors, event payloads, or LLM context before
/// persistence/emission.
#[must_use]
pub fn scrub_internal_obo_tokens(text: &str) -> String {
    scrub_credential(&scrub_credential(text, "eio1."), ADMIN_GRANT_PREFIX)
}

fn scrub_credential(text: &str, prefix: &str) -> String {
    if !text.contains(prefix) {
        return text.to_owned();
    }
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(idx) = rest.find(prefix) {
        out.push_str(&rest[..idx]);
        out.push_str("****");
        let after_prefix = &rest[idx + prefix.len()..];
        let token_len = after_prefix
            .find(|ch: char| !(ch.is_ascii_alphanumeric() || ch == '-' || ch == '_' || ch == '.'))
            .unwrap_or(after_prefix.len());
        rest = &after_prefix[token_len..];
    }
    out.push_str(rest);
    out
}

/// The admin assistant's execution grant (`eag1.<random>`): the credential of
/// one turn, 15 minutes at most, revoked by the event that should end it.
/// Zeroized on drop, redacted in `Debug` and `Display`, and sent strictly in
/// sensitive gRPC metadata of the two admin tool calls. The model never sees it.
#[derive(Clone)]
pub struct AdminGrant(Zeroizing<String>);

impl AdminGrant {
    /// Parses a trimmed `eag1.` grant credential suitable for gRPC metadata.
    #[must_use]
    pub fn new(credential: &str) -> Option<Self> {
        let credential = credential.trim();
        (credential.starts_with(ADMIN_GRANT_PREFIX)
            && credential.len() <= MAX_ADMIN_GRANT_BYTES
            && credential.bytes().all(|byte| (0x21..=0x7e).contains(&byte)))
        .then(|| Self(Zeroizing::new(credential.to_owned())))
    }

    /// Raw credential bytes for metadata attachment only. Never log or place
    /// in LLM context.
    #[must_use]
    pub fn expose(&self) -> &str {
        &self.0
    }

    pub(crate) fn metadata(&self) -> Option<AsciiMetadataValue> {
        let mut value = MetadataValue::try_from(self.0.as_str()).ok()?;
        value.set_sensitive(true);
        Some(value)
    }
}

impl std::fmt::Debug for AdminGrant {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("AdminGrant(<redacted>)")
    }
}

impl std::fmt::Display for AdminGrant {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("<redacted>")
    }
}

/// Signed internal OBO run token (`eio1.<payload>.<mac>`), zeroized on drop,
/// redacted in `Debug`/`Display`, and sent strictly in sensitive gRPC metadata.
#[derive(Clone)]
pub struct InternalRunToken(Zeroizing<String>);

impl InternalRunToken {
    /// Parses a trimmed `eio1.` internal OBO token suitable for gRPC metadata.
    #[must_use]
    pub fn new(token: &str) -> Option<Self> {
        let token = token.trim();
        (token.starts_with("eio1.")
            && token.len() <= MAX_INTERNAL_OBO_TOKEN_BYTES
            && token.bytes().all(|byte| (0x21..=0x7e).contains(&byte)))
        .then(|| Self(Zeroizing::new(token.to_owned())))
    }

    /// Raw token bytes for metadata attachment only. Never log or place in LLM context.
    #[must_use]
    pub fn expose(&self) -> &str {
        &self.0
    }

    pub(crate) fn metadata(&self) -> Option<AsciiMetadataValue> {
        let mut value = MetadataValue::try_from(self.0.as_str()).ok()?;
        value.set_sensitive(true);
        Some(value)
    }
}

impl std::fmt::Debug for InternalRunToken {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("InternalRunToken(<redacted>)")
    }
}

impl std::fmt::Display for InternalRunToken {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("<redacted>")
    }
}

impl std::fmt::Debug for Bearer {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Bearer(<redacted>)")
    }
}

/// The decoded `-bin` trailer `name` of `status`, when it carries one.
pub(crate) fn trailer<M: prost::Message + Default>(
    status: &tonic::Status,
    name: &str,
) -> Option<M> {
    let raw = status.metadata().get_bin(name)?.to_bytes().ok()?;
    M::decode(raw).ok()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_bearer_is_checked_and_never_shown() {
        assert!(Bearer::new("").is_none());
        assert!(Bearer::new("a b").is_none());
        let bearer = Bearer::new(" tok-1 ").expect("bearer");
        assert_eq!(bearer.expose(), "tok-1");
        assert!(!format!("{bearer:?}").contains("tok-1"));
        let request = bearer.request(());
        let value = request.metadata().get("authorization").expect("metadata");
        assert!(value.is_sensitive());
        assert_eq!(value.to_str().ok(), Some("Bearer tok-1"));
    }

    #[test]
    fn internal_run_token_is_redacted_and_scrubbed() {
        assert!(InternalRunToken::new("not-obo").is_none());
        assert!(InternalRunToken::new("eio1.has space").is_none());
        let raw = "eio1.eyJ2IjoxfQ.abcdef123";
        let token = InternalRunToken::new(raw).expect("valid eio1 token");
        assert_eq!(token.expose(), raw);
        assert!(!format!("{token:?}").contains("eio1."));
        assert!(!format!("{token}").contains("eio1."));
        let md = token.metadata().expect("metadata");
        assert!(md.is_sensitive());
        assert_eq!(
            scrub_internal_obo_tokens(&format!("error using token {raw} in call")),
            "error using token **** in call"
        );
    }

    #[test]
    fn an_admin_grant_is_checked_redacted_and_scrubbed() {
        assert!(AdminGrant::new("eio1.not-a-grant").is_none());
        assert!(AdminGrant::new("eag1.has space").is_none());
        assert!(AdminGrant::new(&format!("eag1.{}", "A".repeat(MAX_ADMIN_GRANT_BYTES))).is_none());
        let raw = "eag1.AbCdEf-123_xyz";
        let grant = AdminGrant::new(&format!(" {raw} ")).expect("valid grant");
        assert_eq!(grant.expose(), raw);
        assert!(!format!("{grant:?}").contains("eag1."));
        assert!(!format!("{grant}").contains("eag1."));
        assert!(grant.metadata().expect("metadata").is_sensitive());
        assert_eq!(
            scrub_internal_obo_tokens(&format!("a {raw} and eio1.tok.mac end")),
            "a **** and **** end"
        );
    }

    #[test]
    fn codes_follow_the_http_status() {
        assert_eq!(code_for_http_status(404), tonic::Code::NotFound);
        assert_eq!(code_for_http_status(403), tonic::Code::PermissionDenied);
        assert_eq!(code_for_http_status(409), tonic::Code::Aborted);
        assert_eq!(code_for_http_status(500), tonic::Code::Internal);
    }
}
