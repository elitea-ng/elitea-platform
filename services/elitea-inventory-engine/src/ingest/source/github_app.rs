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
//! The token reaches git the way every other credential does
//! (`elitea-repo-ingest`): as the `Authorization: Basic` header of the
//! clone's requests, user `x-access-token`. It is never part of the clone
//! URL, never written to `.git/config` or anywhere else on disk, never
//! logged and never part of an error. The `repo_config` that carries it to
//! the clone is wiped when the clone is done.
//!
//! The source's host is admitted against `ELITEA_INVENTORY_GIT_ALLOWLIST`
//! before the App is asked for anything: the clone host is derived from the
//! same `base_url` the token is minted at (`api.github.com` clones from
//! `github.com`; a GitHub Enterprise Server API on its own host), and every
//! request of the mint is pinned to that `base_url`'s origin.

use std::sync::{Arc, OnceLock};

use elitea_connectors::egress::OriginGuard;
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
    /// repository it hides) means the installation token may not read the
    /// repository: the token is forgotten, so the next run mints another,
    /// and the error names the permissions the App needs.
    #[must_use]
    pub fn explain(&self, source: &Source, error: EngineError) -> EngineError {
        let Some((client, repository)) = &self.app else {
            return error;
        };
        let refused = error.message.starts_with("Authentication failed")
            || error.message.starts_with("Repository not found");
        if !refused {
            return error;
        }
        client.forget_installation_token();
        EngineError::new(
            ErrorType::Value,
            format!(
                "source '{}': GitHub refused the GitHub App's installation token for cloning '{repository}'. The App needs the Contents (read) and Metadata (read) repository permissions, and the installation must include the repository. ({})",
                source.name, error.message
            ),
        )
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
/// (HTTPS only, no redirects), built once.
fn transport() -> Result<Arc<dyn Transport>, EngineError> {
    static TRANSPORT: OnceLock<Option<Arc<dyn Transport>>> = OnceLock::new();
    TRANSPORT
        .get_or_init(|| {
            elitea_connectors::reqwest013::ReqwestTransport::hardened(&CLIENT_POLICY)
                .ok()
                .map(|transport| Arc::new(transport) as Arc<dyn Transport>)
        })
        .clone()
        .ok_or_else(|| {
            EngineError::new(
                ErrorType::Runtime,
                "the HTTP client for GitHub could not be built",
            )
        })
}

/// The clone configuration of `source`: `repo_config` as it is, or, for a
/// GitHub source whose credential is only a GitHub App, with the App
/// replaced by an installation token for the source repository.
///
/// # Errors
///
/// The source host is not on `allowlist`; the App credential is unusable;
/// or no installation token could be minted (the App is not installed on
/// the repository, lacks a permission, or GitHub did not answer). No error
/// carries the private key, the App's JWT or a token.
pub async fn clone_config(
    source: &Source,
    repo_config: &Value,
    allowlist: &EgressPolicy,
) -> Result<CloneConfig, EngineError> {
    if app_only(source).is_none() {
        return Ok(passthrough(repo_config));
    }
    clone_config_over(source, repo_config, allowlist, transport()?).await
}

/// [`clone_config`] over `transport` (the tests' fake GitHub API).
///
/// # Errors
///
/// As [`clone_config`].
pub async fn clone_config_over(
    source: &Source,
    repo_config: &Value,
    allowlist: &EgressPolicy,
    transport: Arc<dyn Transport>,
) -> Result<CloneConfig, EngineError> {
    let Some(credentials) = app_only(source) else {
        return Ok(passthrough(repo_config));
    };
    // The clone host first: nothing is sent for a host the clone may not
    // reach.
    elitea_repo_ingest::admit(repo_config, allowlist)?;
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
    let origin = OriginGuard::new(config.base_url(), transport);
    let client = GitHubRest::new(config, Arc::new(origin))
        .map_err(|_| unusable("the App private key cannot be read"))?;
    let token = match client.app_git_secret().await {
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
