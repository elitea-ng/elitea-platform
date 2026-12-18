//! GitHub App installation access tokens.
//!
//! A GitHub App signs an RS256 JWT that GitHub accepts only for the App's own
//! endpoints (`/app`, the installation lookup, the token mint). Every other
//! request uses an installation access token minted from that JWT:
//!
//! 1. `GET /repos/{owner}/{repo}/installation` (App JWT) names the
//!    installation the repository belongs to;
//! 2. `POST /app/installations/{id}/access_tokens` (App JWT), narrowed to that
//!    one repository, returns a token valid for about an hour.
//!
//! The token is cached in this process (never persisted, never logged, never
//! returned to a tool or an audit record) per credential, host and
//! repository until five minutes before it expires, and is zeroized when it
//! is dropped. The repository is the one a request names (#3886): a tool
//! call that names a repository other than the toolkit's own gets a token
//! narrowed to that repository, minted from that repository's installation,
//! and is refused (`AppNotInstalled`) when the App is not installed there.
//! A repository other than the configured one is accepted only from an
//! installation on *selected* repositories: an App installed on all of an
//! account's repositories reaches the configured repository only, so the
//! repositories an agent can name are the ones an operator picked. A refusal
//! is remembered for [`REFUSAL_TTL`], so a run that names many uncovered
//! repositories does not sign a JWT and ask GitHub for each call. A request GitHub answers 401 forgets it and mints one more.
//! A caller that holds the token for longer than one request (a git clone)
//! asks for a minimum remaining lifetime instead
//! ([`GitHubRest::app_git_secret_lasting`]): a cached token with less left
//! is replaced by a fresh mint, under the same single flight.
//! GitHub Enterprise Server uses the same endpoints under the credential's
//! `base_url`.
//!
//! The cache key holds a SHA-256 of the private key, not the key: a request
//! that names a known App id with a different key finds nothing cached.

use std::collections::HashMap;
use std::sync::{Arc, Mutex, OnceLock, PoisonError};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use ring::digest::{SHA256, digest};
use serde_json::{Value, json};
use zeroize::Zeroizing;

use super::client::{
    GitHubClientError, GitHubClientErrorCode, GitHubRest, REQUEST_TIMEOUT, error, github_app_jwt,
    github_rate_limited, invalid_configuration, invalid_response, map_transport_error,
    secret_header, validate_repository,
};
use crate::transport::header::{
    ACCEPT, AUTHORIZATION, CONTENT_TYPE, HeaderMap, HeaderName, HeaderValue,
};
use crate::transport::{Method, Request, StatusCode};

/// A token is replaced this long before GitHub expires it.
const REFRESH_MARGIN: Duration = Duration::from_mins(5);
/// The longest remaining lifetime a caller may require of a token. GitHub
/// mints installation tokens for one hour; this leaves room for clock skew
/// between this host and GitHub and for the mint itself.
pub const MAX_MIN_TTL: Duration = Duration::from_mins(50);
/// The most tokens held; the soonest to expire goes first.
const MAX_CACHED: usize = 256;
/// How long a repository the installation does not cover stays refused
/// without asking GitHub again.
const REFUSAL_TTL: Duration = Duration::from_mins(1);
const MAX_ANSWER_BYTES: usize = 64 * 1_024;
const MAX_TOKEN_BYTES: usize = 4 * 1_024;
const ACCEPT_VALUE: &str = "application/vnd.github+json";
const API_VERSION: &str = "2022-11-28";

#[derive(Clone, PartialEq, Eq, Hash)]
struct CacheKey {
    base_url: String,
    app_id: String,
    key_digest: [u8; 32],
    repository: String,
}

struct Cached {
    token: Zeroizing<String>,
    /// GitHub stops accepting it here.
    expires_at: SystemTime,
}

impl Cached {
    /// Whether the token is still accepted `min_ttl` after `now`.
    fn lasts(&self, now: SystemTime, min_ttl: Duration) -> bool {
        now.checked_add(min_ttl)
            .is_some_and(|until| until < self.expires_at)
    }
}

fn cache() -> &'static Mutex<HashMap<CacheKey, Cached>> {
    static CACHE: OnceLock<Mutex<HashMap<CacheKey, Cached>>> = OnceLock::new();
    CACHE.get_or_init(|| Mutex::new(HashMap::new()))
}

/// One lock per key with a mint in flight, so concurrent first calls share
/// one lookup and mint. An entry lives only while someone holds or waits on it.
fn flights() -> &'static Mutex<HashMap<CacheKey, Arc<tokio::sync::Mutex<()>>>> {
    static FLIGHTS: OnceLock<Mutex<HashMap<CacheKey, Arc<tokio::sync::Mutex<()>>>>> =
        OnceLock::new();
    FLIGHTS.get_or_init(|| Mutex::new(HashMap::new()))
}

/// The repositories refused as `AppNotInstalled`, until when.
fn refusals() -> &'static Mutex<HashMap<CacheKey, SystemTime>> {
    static REFUSALS: OnceLock<Mutex<HashMap<CacheKey, SystemTime>>> = OnceLock::new();
    REFUSALS.get_or_init(|| Mutex::new(HashMap::new()))
}

fn remember_refusal(key: &CacheKey, now: SystemTime) {
    let Some(until) = now.checked_add(REFUSAL_TTL) else {
        return;
    };
    let mut guard = refusals().lock().unwrap_or_else(PoisonError::into_inner);
    if guard.len() >= MAX_CACHED && !guard.contains_key(key) {
        guard.retain(|_, until| now < *until);
        if guard.len() >= MAX_CACHED {
            let soonest = guard
                .iter()
                .min_by_key(|(_, until)| **until)
                .map(|(key, _)| key.clone());
            if let Some(soonest) = soonest {
                guard.remove(&soonest);
            }
        }
    }
    guard.insert(key.clone(), until);
}

fn refused_until(key: &CacheKey, now: SystemTime) -> bool {
    refusals()
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .get(key)
        .is_some_and(|until| now < *until)
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Stage {
    Lookup,
    Mint,
}

impl GitHubRest {
    /// Whether this credential is a GitHub App.
    #[must_use]
    pub fn uses_app(&self) -> bool {
        self.config.auth().app().is_some()
    }

    fn cache_key(&self, repository: &str) -> Option<CacheKey> {
        let (app_id, private_key) = self.config.auth().app()?;
        let mut key_digest = [0_u8; 32];
        key_digest.copy_from_slice(digest(&SHA256, private_key.as_bytes()).as_ref());
        Some(CacheKey {
            base_url: self.config.base_url().as_str().to_owned(),
            app_id: app_id.to_owned(),
            key_digest,
            repository: repository.to_ascii_lowercase(),
        })
    }

    /// The cached installation token for `repository` while GitHub still
    /// accepts it.
    pub(super) fn cached_installation_token(
        &self,
        repository: &str,
        now: SystemTime,
    ) -> Option<Zeroizing<String>> {
        let key = self.cache_key(repository)?;
        let guard = cache().lock().unwrap_or_else(PoisonError::into_inner);
        guard
            .get(&key)
            .filter(|entry| now < entry.expires_at)
            .map(|entry| entry.token.clone())
    }

    /// Drop the cached token of the configured repository (GitHub refused
    /// it).
    pub fn forget_installation_token(&self) {
        self.forget_installation_token_for(self.config.repository());
    }

    /// Drop the cached token of `repository` (GitHub refused it), and a
    /// remembered refusal of it.
    pub fn forget_installation_token_for(&self, repository: &str) {
        if let Some(key) = self.cache_key(repository) {
            cache()
                .lock()
                .unwrap_or_else(PoisonError::into_inner)
                .remove(&key);
            refusals()
                .lock()
                .unwrap_or_else(PoisonError::into_inner)
                .remove(&key);
        }
    }

    /// `true` for a 401 under a GitHub App: the installation token is stale.
    pub(super) fn token_was_refused(&self, failure: &GitHubClientError) -> bool {
        self.uses_app() && failure.code() == GitHubClientErrorCode::Authentication
    }

    /// Make sure an installation token that lasts is cached for the
    /// configured repository. A no-op for a token, basic or anonymous
    /// credential. Call it before building a request for that repository.
    pub async fn prepare(&self) -> Result<(), GitHubClientError> {
        self.prepare_for(self.config.repository()).await
    }

    /// [`Self::prepare`] for `repository` (`owner/name`), which may be
    /// another repository than the configured one: the token is minted from
    /// the installation that covers `repository` and narrowed to it. An App
    /// not installed there is `AppNotInstalled`, before any request for it.
    pub async fn prepare_for(&self, repository: &str) -> Result<(), GitHubClientError> {
        self.prepare_lasting_at(repository, SystemTime::now(), REFRESH_MARGIN)
            .await
    }

    /// [`Self::prepare_for`] at `now`, requiring the cached token to be accepted for
    /// at least `min_ttl` more (never less than the refresh margin). A
    /// fresh token that would not last that long is an error, not a token.
    pub(super) async fn prepare_lasting_at(
        &self,
        repository: &str,
        now: SystemTime,
        min_ttl: Duration,
    ) -> Result<(), GitHubClientError> {
        let Some(key) = self.cache_key(repository) else {
            return Ok(());
        };
        if min_ttl > MAX_MIN_TTL {
            return Err(invalid_configuration());
        }
        if refused_until(&key, now) {
            return Err(error(GitHubClientErrorCode::AppNotInstalled));
        }
        let min_ttl = min_ttl.max(REFRESH_MARGIN);
        let is_fresh = |key: &CacheKey| {
            cache()
                .lock()
                .unwrap_or_else(PoisonError::into_inner)
                .get(key)
                .is_some_and(|entry| entry.lasts(now, min_ttl))
        };
        if is_fresh(&key) {
            return Ok(());
        }
        let flight = Arc::clone(
            flights()
                .lock()
                .unwrap_or_else(PoisonError::into_inner)
                .entry(key.clone())
                .or_default(),
        );
        let result = {
            let _turn = flight.lock().await;
            // A caller ahead of this one may have minted while it waited.
            if is_fresh(&key) {
                Ok(())
            } else {
                match self.mint_and_store(repository, &key, now).await {
                    // GitHub answered with a token shorter-lived than a
                    // caller that asked for a lifetime needs. The default
                    // (per-request) callers keep using such a token.
                    Ok(()) if min_ttl > REFRESH_MARGIN && !is_fresh(&key) => {
                        Err(invalid_response())
                    }
                    other => other,
                }
            }
        };
        let mut waiting = flights().lock().unwrap_or_else(PoisonError::into_inner);
        // `flight` and the map hold it; anyone else still waiting makes three.
        if Arc::strong_count(&flight) <= 2 {
            waiting.remove(&key);
        }
        result
    }

    async fn mint_and_store(
        &self,
        repository: &str,
        key: &CacheKey,
        now: SystemTime,
    ) -> Result<(), GitHubClientError> {
        let entry = match self.mint(repository, now).await {
            Ok(entry) => entry,
            Err(failure) => {
                if failure.code() == GitHubClientErrorCode::AppNotInstalled {
                    remember_refusal(key, now);
                }
                return Err(failure);
            }
        };
        let mut guard = cache().lock().unwrap_or_else(PoisonError::into_inner);
        if guard.len() >= MAX_CACHED && !guard.contains_key(key) {
            guard.retain(|_, entry| now < entry.expires_at);
        }
        if guard.len() >= MAX_CACHED && !guard.contains_key(key) {
            let soonest = guard
                .iter()
                .min_by_key(|(_, entry)| entry.expires_at)
                .map(|(key, _)| key.clone());
            if let Some(soonest) = soonest {
                guard.remove(&soonest);
            }
        }
        guard.insert(key.clone(), entry);
        Ok(())
    }

    /// The secret a git client presents (user `x-access-token`) for this App's
    /// repository: an installation token with time left. `None` for any
    /// other credential.
    pub async fn app_git_secret(&self) -> Result<Option<Zeroizing<String>>, GitHubClientError> {
        self.app_git_secret_lasting(REFRESH_MARGIN).await
    }

    /// [`Self::app_git_secret`] that GitHub still accepts `min_ttl` from
    /// now: a cached token with less left is replaced by a fresh mint. For a
    /// caller that holds the token for a while (a clone with a deadline).
    ///
    /// # Errors
    ///
    /// `InvalidConfiguration`, before any request, when `min_ttl` is above
    /// [`MAX_MIN_TTL`] (no installation token lasts that long); otherwise
    /// the failures of the lookup and the mint.
    pub async fn app_git_secret_lasting(
        &self,
        min_ttl: Duration,
    ) -> Result<Option<Zeroizing<String>>, GitHubClientError> {
        self.app_git_secret_lasting_at(SystemTime::now(), min_ttl)
            .await
    }

    pub(super) async fn app_git_secret_lasting_at(
        &self,
        now: SystemTime,
        min_ttl: Duration,
    ) -> Result<Option<Zeroizing<String>>, GitHubClientError> {
        if !self.uses_app() {
            return Ok(None);
        }
        let repository = self.config.repository();
        self.prepare_lasting_at(repository, now, min_ttl).await?;
        let key = self
            .cache_key(repository)
            .ok_or_else(invalid_configuration)?;
        // The default caller takes any token GitHub still accepts (as a
        // request does); a caller that asked for a lifetime gets one only.
        let needed = if min_ttl > REFRESH_MARGIN {
            min_ttl
        } else {
            Duration::ZERO
        };
        let guard = cache().lock().unwrap_or_else(PoisonError::into_inner);
        guard
            .get(&key)
            .filter(|entry| entry.lasts(now, needed))
            .map(|entry| Some(entry.token.clone()))
            .ok_or_else(|| error(GitHubClientErrorCode::Authentication))
    }

    fn app_request(
        &self,
        method: Method,
        path: &[&str],
        body: Option<&Value>,
        now: SystemTime,
    ) -> Result<Request, GitHubClientError> {
        let (app_id, private_key) = self.config.auth().app().ok_or_else(invalid_configuration)?;
        let jwt = github_app_jwt(app_id, private_key, now)?;
        let mut request = Request::new(method, self.endpoint(path)?);
        let headers = request.headers_mut();
        headers.insert(ACCEPT, HeaderValue::from_static(ACCEPT_VALUE));
        headers.insert(
            HeaderName::from_static("x-github-api-version"),
            HeaderValue::from_static(API_VERSION),
        );
        headers.insert(AUTHORIZATION, secret_header("Bearer ", &jwt)?);
        if let Some(body) = body {
            headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
            *request.body_mut() = Some(
                serde_json::to_vec(body)
                    .map_err(|_| invalid_configuration())?
                    .into(),
            );
        }
        *request.timeout_mut() = Some(REQUEST_TIMEOUT);
        Ok(request)
    }

    async fn app_call(&self, request: Request, stage: Stage) -> Result<Value, GitHubClientError> {
        let mut response = self
            .transport
            .execute(request)
            .await
            .map_err(map_transport_error)?;
        map_app_status(response.status(), response.headers(), stage)?;
        if response.declares_more_than(MAX_ANSWER_BYTES) {
            return Err(error(GitHubClientErrorCode::ResourceExhausted));
        }
        let body = response
            .bytes_within(MAX_ANSWER_BYTES)
            .await
            .map_err(map_transport_error)?
            .ok_or_else(|| error(GitHubClientErrorCode::ResourceExhausted))?;
        serde_json::from_slice(&body).map_err(|_| invalid_response())
    }

    /// Look up the installation that covers `repository` and mint a token
    /// narrowed to it.
    async fn mint(&self, repository: &str, now: SystemTime) -> Result<Cached, GitHubClientError> {
        let (owner, name) = validate_repository(repository)?;
        let lookup = self.app_request(
            Method::GET,
            &["repos", owner, name, "installation"],
            None,
            now,
        )?;
        let installation = self.app_call(lookup, Stage::Lookup).await?;
        // Another repository than the configured one only from an
        // installation on selected repositories (see the module docs).
        if !repository.eq_ignore_ascii_case(self.config.repository())
            && installation
                .get("repository_selection")
                .and_then(Value::as_str)
                != Some("selected")
        {
            return Err(error(GitHubClientErrorCode::AppNotInstalled));
        }
        let id = installation
            .get("id")
            .and_then(Value::as_u64)
            .ok_or_else(invalid_response)?
            .to_string();
        let mint = self.app_request(
            Method::POST,
            &["app", "installations", &id, "access_tokens"],
            Some(&json!({"repositories": [name]})),
            now,
        )?;
        let answer = self.app_call(mint, Stage::Mint).await?;
        let token = answer
            .get("token")
            .and_then(Value::as_str)
            .filter(|token| {
                !token.is_empty()
                    && token.len() <= MAX_TOKEN_BYTES
                    && token.bytes().all(|byte| byte.is_ascii_graphic())
            })
            .map(|token| Zeroizing::new(token.to_owned()))
            .ok_or_else(invalid_response)?;
        let expires_at = answer
            .get("expires_at")
            .and_then(Value::as_str)
            .and_then(parse_expiry)
            .ok_or_else(invalid_response)?;
        Ok(Cached { token, expires_at })
    }
}

fn parse_expiry(text: &str) -> Option<SystemTime> {
    let seconds = chrono::DateTime::parse_from_rfc3339(text).ok()?.timestamp();
    UNIX_EPOCH.checked_add(Duration::from_secs(u64::try_from(seconds).ok()?))
}

/// The failure for a lookup or mint answer; GitHub's body is never read for
/// it.
fn map_app_status(
    status: StatusCode,
    headers: &HeaderMap,
    stage: Stage,
) -> Result<(), GitHubClientError> {
    let expected = match stage {
        Stage::Lookup => StatusCode::OK,
        Stage::Mint => StatusCode::CREATED,
    };
    if status == expected {
        return Ok(());
    }
    Err(error(match status {
        StatusCode::UNAUTHORIZED => GitHubClientErrorCode::Authentication,
        StatusCode::FORBIDDEN if github_rate_limited(headers) => GitHubClientErrorCode::RateLimited,
        StatusCode::FORBIDDEN => GitHubClientErrorCode::AppLacksPermission,
        StatusCode::NOT_FOUND => GitHubClientErrorCode::AppNotInstalled,
        // The mint names a repository the installation does not include.
        StatusCode::UNPROCESSABLE_ENTITY if stage == Stage::Mint => {
            GitHubClientErrorCode::AppNotInstalled
        }
        StatusCode::UNPROCESSABLE_ENTITY => GitHubClientErrorCode::InvalidInput,
        StatusCode::TOO_MANY_REQUESTS => GitHubClientErrorCode::RateLimited,
        status if status.is_server_error() => GitHubClientErrorCode::DependencyUnavailable,
        _ => GitHubClientErrorCode::InvalidResponse,
    }))
}

#[cfg(test)]
mod pem_tests;
#[cfg(test)]
mod tests;
