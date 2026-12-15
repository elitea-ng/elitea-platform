//! The clone credential of a source whose toolkit authenticates as a GitHub
//! App (#3886).
//!
//! A GitHub App has no secret git accepts. The clone presents an
//! installation access token instead, minted by the connectors' GitHub
//! client (`GitHubRest::app_git_secret`, #3855): the installation lookup for
//! the source repository, then a token narrowed to that one repository,
//! cached in this process until five minutes before it expires. Nothing
//! here mints on its own.
//!
//! The clone holds the token until its own deadline, so it asks for a token
//! that GitHub still accepts for the clone timeout plus [`CLONE_MARGIN`]
//! (`GitHubRest::app_git_secret_lasting`): a cached token with less left is
//! replaced by a fresh mint before the clone starts. A clone timeout no
//! fresh token can cover is refused, with a named configuration error,
//! before GitHub is asked for anything.
//!
//! The token reaches git the way every other credential does
//! (`elitea-repo-ingest`): as the `Authorization: Basic` header of the
//! clone's requests, user `x-access-token`. It is never part of the clone
//! URL, never written to `.git/config` or anywhere else on disk, never
//! logged and never part of an error. The `repo_config` that carries it to
//! the clone is wiped when the clone is done.
//!
//! # Which allowlist the token request is checked against
//!
//! `ELITEA_INVENTORY_GIT_ALLOWLIST`, the clone's own, and nothing else. The
//! clone host is derived from the credential's `base_url` (the
//! `elitea-repo-ingest` rule): `https://api.github.com` clones from
//! `github.com`, and any other `base_url` (a GitHub Enterprise Server's
//! `https://ghe.example.com/api/v3`) clones from its own host. That clone
//! host is admitted BEFORE the App is asked for anything, and the API host
//! must then be the admitted host itself or, for `github.com` only,
//! `api.github.com` ([`api_host_matches`]); anything else is refused. So
//! the usual `github.com` entry admits a github.com App source, a GHE source
//! needs its own host listed (as its clone already did), and no entry admits
//! a request to a host the clone could not reach anyway. This is safe
//! because the mint sends nothing a clone does not: it goes to the same
//! GitHub the clone goes to (public GitHub's API lives on a fixed, separate
//! name), and every request of it is pinned to the `base_url` origin
//! (`OriginGuard`, HTTPS only, no redirects).

use std::sync::{Arc, OnceLock};
use std::time::Duration;

use elitea_connectors::egress::OriginGuard;
use elitea_connectors::github::MAX_MIN_TTL;
use elitea_connectors::github::client::{
    CLIENT_POLICY, GitHubClientError, GitHubClientErrorCode, GitHubRest,
};
use elitea_connectors::github::config::GitHubToolkitConfig;
use elitea_connectors::transport::Transport;
use elitea_engine_core::errors::{EngineError, ErrorType};
use elitea_repo_ingest::egress::EgressPolicy;
use serde_json::{Map, Value, json};
use zeroize::Zeroize as _;

use super::{Source, SourceKind, text, truthy};

/// The git user an installation token is presented as.
const TOKEN_USER: &str = "x-access-token";
/// GitHub's API when the credential names none (`elitea-repo-ingest`'s
/// default too).
const DEFAULT_BASE_URL: &str = "https://api.github.com";
/// How much longer than the clone timeout the token must last: the time
/// between the mint and the clone's first request, and clock skew.
pub const CLONE_MARGIN: Duration = Duration::from_mins(5);

/// The `repo_config` a clone uses, and the App client that minted its
/// token, if any. Dropping it wipes the token from the configuration.
pub struct CloneConfig {
    repo_config: Value,
    app: Option<(GitHubRest, String)>,
}

impl CloneConfig {
    /// The configuration `elitea_repo_ingest::ingest` clones.
    #[must_use]
    pub fn repo_config(&self) -> &Value {
        &self.repo_config
    }

    /// Whether the clone presents an installation token of a GitHub App.
    #[must_use]
    pub fn uses_app(&self) -> bool {
        self.app.is_some()
    }

    /// The clone's failure as the source's user should read it. Under a
    /// GitHub App, git's refusal (an authentication failure, or a
    /// repository it hides) forgets the token, so the next run mints
    /// another, and the clone's own error (its type and its text) is kept
    /// with a hint added: the refusal has other causes too (a rate limit, an
    /// IP allowlist, a token revoked on GitHub's side), so the hint
    /// names what to check rather than claiming one cause.
    #[must_use]
    pub fn explain(&self, error: EngineError) -> EngineError {
        let Some((client, _)) = &self.app else {
            return error;
        };
        let refused = error.message.starts_with("Authentication failed")
            || error.message.starts_with("Repository not found");
        if !refused {
            return error;
        }
        client.forget_installation_token();
        EngineError {
            message: format!(
                "{} The source authenticates as a GitHub App: check that the App is installed on this repository with the Contents (read) and Metadata (read) permissions. The next run gets a new token.",
                error.message
            ),
            ..error
        }
    }
}

impl Drop for CloneConfig {
    fn drop(&mut self) {
        if self.app.is_none() {
            return;
        }
        if let Some(Value::String(token)) = self
            .repo_config
            .get_mut("provider_config")
            .and_then(|config| config.get_mut("access_token"))
        {
            token.zeroize();
        }
    }
}

/// The transport of the mint: the engines' hardened reqwest 0.13 client
/// (HTTPS only, no redirects). Only a client that was built is kept; a
/// failed build is tried again by the next source.
fn transport() -> Result<Arc<dyn Transport>, EngineError> {
    static TRANSPORT: OnceLock<Arc<dyn Transport>> = OnceLock::new();
    if let Some(transport) = TRANSPORT.get() {
        return Ok(Arc::clone(transport));
    }
    let built = elitea_connectors::reqwest013::ReqwestTransport::hardened(&CLIENT_POLICY).map_err(
        |_| {
            EngineError::new(
                ErrorType::Runtime,
                "the HTTP client for GitHub could not be built",
            )
        },
    )?;
    Ok(Arc::clone(
        TRANSPORT.get_or_init(|| Arc::new(built) as Arc<dyn Transport>),
    ))
}

/// The clone configuration of `source`: `repo_config` as it is, or, for a
/// GitHub source whose credential is only a GitHub App, with the App
/// replaced by an installation token for the source repository.
///
/// # Errors
///
/// The source host is not on `allowlist`; `clone_timeout` is longer than
/// an installation token can be guaranteed to last; the App credential is
/// unusable; or no installation token could be minted (the App is not
/// installed on the repository, lacks a permission, or GitHub did not
/// answer). No error carries the private key, the App's JWT or a token.
pub async fn clone_config(
    source: &Source,
    repo_config: &Value,
    allowlist: &EgressPolicy,
    clone_timeout: Duration,
) -> Result<CloneConfig, EngineError> {
    if app_only(source).is_none() {
        return Ok(passthrough(repo_config));
    }
    clone_config_with(source, repo_config, allowlist, clone_timeout, transport()?).await
}

/// TEST ONLY: [`clone_config`] over `transport`, the tests' fake GitHub API
/// (the end-to-end test needs the `loopback-git-http` feature anyway).
///
/// # Errors
///
/// As [`clone_config`].
#[cfg(any(test, feature = "loopback-git-http"))]
pub async fn clone_config_over(
    source: &Source,
    repo_config: &Value,
    allowlist: &EgressPolicy,
    clone_timeout: Duration,
    transport: Arc<dyn Transport>,
) -> Result<CloneConfig, EngineError> {
    clone_config_with(source, repo_config, allowlist, clone_timeout, transport).await
}

async fn clone_config_with(
    source: &Source,
    repo_config: &Value,
    allowlist: &EgressPolicy,
    clone_timeout: Duration,
    transport: Arc<dyn Transport>,
) -> Result<CloneConfig, EngineError> {
    let Some(credentials) = app_only(source) else {
        return Ok(passthrough(repo_config));
    };
    let min_ttl = token_lifetime(clone_timeout)?;
    // The clone host first: nothing is sent for a host the clone may not
    // reach.
    let admitted = elitea_repo_ingest::admit(repo_config, allowlist)?;
    let repository = truthy(source.settings.get("repository"))
        .map(text)
        .ok_or_else(|| {
            EngineError::new(
                ErrorType::Value,
                format!("source '{}' names no repository", source.name),
            )
        })?;
    let base_url =
        truthy(credentials.get("base_url")).map_or_else(|| DEFAULT_BASE_URL.to_owned(), text);
    let mut configuration = credentials.clone();
    configuration.insert("base_url".to_owned(), Value::String(base_url));
    let settings = json!({
        "github_configuration": configuration,
        "repository": repository,
    });
    let unusable = |reason: &str| {
        EngineError::new(
            ErrorType::Value,
            format!(
                "source '{}' authenticates as a GitHub App, but its credential is unusable: {reason}",
                source.name
            ),
        )
    };
    let config = GitHubToolkitConfig::parse(settings.as_object().unwrap_or(&Map::new()))
        .map_err(|fault| unusable(&fault.to_string()))?;
    if !api_host_matches(admitted.target().host(), config.base_url()) {
        return Err(EngineError::new(
            ErrorType::Value,
            format!(
                "source '{}' authenticates as a GitHub App, but its base URL's host is not the host the repository is cloned from, so no installation token is requested",
                source.name
            ),
        ));
    }
    let origin = OriginGuard::new(config.base_url(), transport);
    let client = GitHubRest::new(config, Arc::new(origin))
        .map_err(|_| unusable("the App private key cannot be read"))?;
    let token = match client.app_git_secret_lasting(min_ttl).await {
        Ok(Some(token)) => token,
        Ok(None) => return Ok(passthrough(repo_config)),
        Err(failure) => return Err(mint_refused(source, &repository, &failure)),
    };
    let mut repo_config = repo_config.clone();
    let mut provider_config = Map::new();
    if let Some(base_url) = credentials.get("base_url") {
        provider_config.insert("base_url".to_owned(), base_url.clone());
    }
    provider_config.insert("username".to_owned(), Value::String(TOKEN_USER.to_owned()));
    provider_config.insert(
        "access_token".to_owned(),
        Value::String(token.as_str().to_owned()),
    );
    if let Some(fields) = repo_config.as_object_mut() {
        fields.insert("provider_config".to_owned(), Value::Object(provider_config));
    }
    Ok(CloneConfig {
        repo_config,
        app: Some((client, repository)),
    })
}

/// How long the clone's token must last: the clone timeout plus
/// [`CLONE_MARGIN`]. Refused when no fresh installation token is
/// guaranteed to last that long (GitHub mints them for an hour).
///
/// # Errors
///
/// A `ValueError` naming the setting to lower.
pub fn token_lifetime(clone_timeout: Duration) -> Result<Duration, EngineError> {
    clone_timeout
        .checked_add(CLONE_MARGIN)
        .filter(|needed| *needed <= MAX_MIN_TTL)
        .ok_or_else(|| {
            EngineError::new(
                ErrorType::Value,
                format!(
                    "ELITEA_INVENTORY_CLONE_TIMEOUT_SECONDS is {} s, but a GitHub App source's installation token is only guaranteed for {} s after it is minted, and the clone needs it for the timeout plus {} s; lower the clone timeout to at most {} s to ingest GitHub App sources",
                    clone_timeout.as_secs(),
                    MAX_MIN_TTL.as_secs(),
                    CLONE_MARGIN.as_secs(),
                    MAX_MIN_TTL.saturating_sub(CLONE_MARGIN).as_secs()
                ),
            )
        })
}

/// Whether the mint's API host is the admitted clone host, or public
/// GitHub's API for a `github.com` clone. The host comparison is the
/// `host[:port]` form `elitea-repo-ingest` admits.
fn api_host_matches(clone_host: &str, base_url: &elitea_connectors::transport::Url) -> bool {
    let Some(host) = base_url.host_str() else {
        return false;
    };
    let host = host.to_ascii_lowercase();
    let api = match base_url.port() {
        Some(port) => format!("{host}:{port}"),
        None => host.clone(),
    };
    api == clone_host || (host == "api.github.com" && clone_host == "github.com")
}

fn passthrough(repo_config: &Value) -> CloneConfig {
    CloneConfig {
        repo_config: repo_config.clone(),
        app: None,
    }
}

/// The credential block of a GitHub source that names a GitHub App and no
/// token, user or password (those win over an App, as in the toolkit).
fn app_only(source: &Source) -> Option<&Map<String, Value>> {
    if source.kind != SourceKind::GitHub {
        return None;
    }
    let Some(Value::Object(credentials)) = source.settings.get(source.kind.credential_key()) else {
        return None;
    };
    let has_secret = ["access_token", "username", "password"]
        .iter()
        .any(|name| truthy(credentials.get(*name)).is_some());
    (!has_secret && truthy(credentials.get("app_id")).is_some()).then_some(credentials)
}

/// Why no installation token was minted. Data-free: GitHub's answer is not
/// echoed, and no credential is named.
fn mint_refused(source: &Source, repository: &str, failure: &GitHubClientError) -> EngineError {
    let (kind, reason) = match failure.code() {
        GitHubClientErrorCode::AppNotInstalled => (
            ErrorType::Value,
            format!(
                "the GitHub App is not installed on '{repository}'; install it on that repository, or add the repository to the installation"
            ),
        ),
        GitHubClientErrorCode::AppLacksPermission => (
            ErrorType::Value,
            format!(
                "the GitHub App lacks a permission it needs on '{repository}'; grant it Contents (read) and Metadata (read) and accept the new permissions on the installation"
            ),
        ),
        GitHubClientErrorCode::Authentication => (
            ErrorType::Value,
            "GitHub refused the App's own credential; check the App ID and the private key"
                .to_owned(),
        ),
        GitHubClientErrorCode::EgressRefused => (
            ErrorType::Value,
            "a request left the source's base URL and was refused".to_owned(),
        ),
        GitHubClientErrorCode::RateLimited => (
            ErrorType::Runtime,
            "GitHub's rate limit refused the request; try again later".to_owned(),
        ),
        GitHubClientErrorCode::Timeout | GitHubClientErrorCode::DependencyUnavailable => (
            ErrorType::Runtime,
            "GitHub did not answer; try again later".to_owned(),
        ),
        _ => (
            ErrorType::Runtime,
            "GitHub's answer could not be used".to_owned(),
        ),
    };
    EngineError::new(
        kind,
        format!(
            "source '{}' authenticates as a GitHub App and no installation token could be minted: {reason}",
            source.name
        ),
    )
}

#[cfg(test)]
mod tests;
