//! A GitHub App source over a fake GitHub API (no network, a throwaway key,
//! made-up tokens). The token cache is process-wide: each test names its
//! own repository.

use std::sync::{Arc, Mutex};

use async_trait::async_trait;
use elitea_connectors::transport::{
    HeaderMap, Request, Response, StatusCode, Transport, TransportError,
};
use elitea_repo_ingest::egress::EgressPolicy;
use elitea_repo_ingest::providers::clone_target;
use serde_json::{Value, json};

use super::super::{DEFAULT_SOURCE_TYPES, Source};
use super::{api_host_matches, clone_config_over, passthrough, token_lifetime};
use elitea_engine_core::errors::{EngineError, ErrorType};

/// The connectors' own throwaway test key (`app_token/tests.rs`).
const KEY_BODY: &str = "MIIEvgIBADANBgkqhkiG9w0BAQEFAASCBKgwggSkAgEAAoIBAQDIp4UApaJQ247TbIW43Pg8S+GVMRT6qsdhbg6iSSL6a3qwH4VYLIFcw73rXtRnYrxTasyqi3JwWwDO8xay7FCPuWlyQbnjQjhBnMz3M57riwYhR69PWTL2E9m8CucL9tVtRDLoPhN2dYdTG/qd1WUxdBJEvnXovJImufpEtLihATWNfou3XQxySk8R7Od3diY/rv55YS6x1xZG536JgoZr4UAOr8NYDTE5tBqqc4AYc3LyLjW9VbKISWFlyIHtFU1YESRcUtVswJ1JFtTypQvPWuCiY39M+mv52q/BE9uoODtt19pt2Nsi2FEKjTEVmDMIkJoaAzJReqVeiW4VQkmzAgMBAAECggEAI6TukZDa5rY6BwDOOGq4hi2Moy4W5fiUdpBQdS+80PNq1gKjc2hkipATGs67uKnnfoIIXXtsFt1zpU+1ho9IOF/dhXh7hw1qZO1v07IN1xXZPuw3DkdwMBqSoT7mkE+G1mQ5DtyIJJD4OyFLQeJ4mXJfFGspEvD8nXiIJtBbw+3cMzbUJRYwTWfTxIHfkq7uuXUs1zn3hGm1Ku3WIQo/e3+y1eiecSTqJqrGGWLtZjB6689c59RI0leT6jM4tizOIQ3BkUXAetn/HRFbKZRcNFhh0e7+G6QIVTFX/wXHbLZsJWkPzHxNX2USoWqgpnmgiGZSGTbAt/CJ492NeX0K8QKBgQD4W6jcKVAjlu6SKrhVlhO8RdjYs4IC+Mi4/1eyhvCtgtPhrHxWb/5zHPrlYZrt3E5rdhvcshNkcOM9cS1MxwPCnJshs+eWnjXwkl+tWy3ceroc21xAhu9XHrPqNLuyX04YHV/B0Rg23aC+/C8aQmikq30yeLxFpTiz0jQdSDgnFwKBgQDO1BfuiMQBoDRDYfUx3NfwJXcw5AX81U625OU5aOZc5WBC3I/F4W5S5r3D3CbsiunD+JGxxEuR+xFjSinxQkT9hQ/Vjp5PX53wJ1WmGQmM/VyBlSN6htfCR/Y8ra9nuUiV1qphlTrckdy1wY2VreK/RG3QZcFRlrlv+mFWGXaTxQKBgQC/yYCHq3uQUDChPU4mAYPyAvomtdBzXQ0cF0rwuVXIl9vpTNqjoU6cNEfntM0AW/1O7OEtN3LUQHyq6Ogzfwf/VBJUH2p6nGhJA6/Q3jV3Kmrod9kwl0LiQvpqpRhA8WoMIzrcIA0T6WgFtBbnr1rBtxAyVpwFKEa2TmAiMK/0NwKBgDW7gCQmP9W0Sx+eWVcE6symzxpSgwO2XubA/JQ3nnFP3fxA1NExybmb3Hz/utUFGcohz6gBOSjJszC6Wb8l2kqKwRxYGuTAEIYNkgC+zG5mfBvmJPt2AKOmkmAdN06ZIjRbOpRzcoFPG6nUiPXz4M6T9nuHk/ugTri6sYLuxpGJAoGBALI0mlazlyncjdZYq8GNnN8HaQu6uMahky1cgJjnN5LSq8jC03gEhHwyPlFSmjKVXD0En2YyQC5dEZAtFde76EJMAqtU3ZbEDADY/0H1ajcguEPUXBtey/xQ2y5tWgsXtaF0PeIfamGlgC2pAnH72m5MbRKuM5IiUql/qXNlOreq";

const CANARY: &str = "ghs_inventory-canary-3886";
/// `IngestLimits`' default clone timeout.
const TEN_MINUTES: std::time::Duration = std::time::Duration::from_mins(10);
/// `Basic base64("x-access-token:" + CANARY)`.
const CANARY_HEADER: &str = "Basic eC1hY2Nlc3MtdG9rZW46Z2hzX2ludmVudG9yeS1jYW5hcnktMzg4Ng==";

type Handler = dyn Fn(&Request) -> (StatusCode, Value) + Send + Sync;

struct FakeGitHub {
    handler: Box<Handler>,
    seen: Mutex<Vec<Request>>,
}

impl FakeGitHub {
    fn new(handler: impl Fn(&Request) -> (StatusCode, Value) + Send + Sync + 'static) -> Arc<Self> {
        Arc::new(Self {
            handler: Box::new(handler),
            seen: Mutex::new(Vec::new()),
        })
    }

    /// `METHOD path`, one per request.
    fn lines(&self) -> Vec<String> {
        self.seen
            .lock()
            .expect("lock")
            .iter()
            .map(|request| format!("{} {}", request.method(), request.url().path()))
            .collect()
    }

    fn mint_body(&self) -> Option<Value> {
        self.seen
            .lock()
            .expect("lock")
            .iter()
            .find(|request| request.url().path().ends_with("/access_tokens"))
            .and_then(|request| request.body()?.as_bytes().map(<[u8]>::to_vec))
            .and_then(|bytes| serde_json::from_slice(&bytes).ok())
    }
}

#[async_trait]
impl Transport for FakeGitHub {
    async fn execute(&self, request: Request) -> Result<Response, TransportError> {
        let (status, body) = (self.handler)(&request);
        self.seen.lock().expect("lock").push(request);
        Ok(Response::from_bytes(
            status,
            HeaderMap::new(),
            body.to_string(),
        ))
    }
}

fn expires_in_an_hour() -> String {
    jiff::Timestamp::now()
        .checked_add(jiff::SignedDuration::from_hours(1))
        .expect("a time")
        .to_string()
}

/// The installation lookup answers 77; the mint answers `CANARY`.
fn installed(request: &Request) -> (StatusCode, Value) {
    if request.url().path().ends_with("/installation") {
        (StatusCode::OK, json!({"id": 77}))
    } else {
        (
            StatusCode::CREATED,
            json!({"token": CANARY, "expires_at": expires_in_an_hour()}),
        )
    }
}

fn app_source(repository: &str, extra: &Value) -> Source {
    let mut credentials = json!({
        "base_url": "https://api.github.com",
        "app_id": "4242",
        "app_private_key": format!("-----BEGIN PRIVATE KEY-----\n{KEY_BODY}\n-----END PRIVATE KEY-----"),
    });
    if let (Value::Object(fields), Value::Object(more)) = (&mut credentials, extra) {
        fields.extend(more.clone());
    }
    let allowed: Vec<String> = DEFAULT_SOURCE_TYPES
        .iter()
        .map(|t| (*t).to_owned())
        .collect();
    Source::parse(
        Some(&json!({
            "toolkit_id": 9,
            "type": "github",
            "name": "app-source",
            "github_configuration": credentials,
            "repository": repository,
        })),
        &allowed,
    )
    .expect("a source")
}

fn github_only() -> EgressPolicy {
    EgressPolicy::parse(Some("github.com"))
}

fn assert_no_secret(text: &str) {
    assert!(!text.contains(CANARY), "{text}");
    assert!(!text.contains(KEY_BODY), "{text}");
    assert!(!text.contains("PRIVATE KEY"), "{text}");
}

#[tokio::test]
async fn an_app_source_clones_with_an_installation_token_for_its_repository() {
    let source = app_source("o/app-clone", &json!({}));
    let repo_config = source.repo_config().expect("an App source maps to a clone");
    let github = FakeGitHub::new(installed);
    let config = clone_config_over(
        &source,
        &repo_config,
        &github_only(),
        TEN_MINUTES,
        github.clone(),
    )
    .await
    .expect("a token is minted");

    assert!(config.uses_app());
    assert_eq!(
        github.lines(),
        [
            "GET /repos/o/app-clone/installation",
            "POST /app/installations/77/access_tokens"
        ]
    );
    assert_eq!(
        github.mint_body(),
        Some(json!({"repositories": ["app-clone"]})),
        "the token is narrowed to the source repository"
    );
    let target = clone_target(config.repo_config()).expect("a clone target");
    assert_eq!(target.url(), "https://github.com/o/app-clone.git");
    assert_eq!(target.auth_method(), "token");
    assert_eq!(
        target.authorization().map(|a| a.expose().to_owned()),
        Some(CANARY_HEADER.to_owned()),
        "git presents the token as x-access-token over HTTPS"
    );
    assert_no_secret(&format!("{target:?}"));

    // A second clone of the same repository reuses the cached token.
    let again = clone_config_over(
        &source,
        &repo_config,
        &github_only(),
        TEN_MINUTES,
        github.clone(),
    )
    .await
    .expect("a cached token");
    assert!(again.uses_app());
    assert_eq!(github.lines().len(), 2, "{:?}", github.lines());
}

fn refusal(outcome: Result<super::CloneConfig, EngineError>) -> EngineError {
    match outcome {
        Ok(_) => panic!("refused"),
        Err(error) => {
            assert_no_secret(&error.message);
            error
        }
    }
}

#[tokio::test]
async fn an_app_not_installed_on_the_repository_is_named() {
    let source = app_source("o/app-not-installed", &json!({}));
    let repo_config = source.repo_config().expect("maps");
    let github = FakeGitHub::new(|_| (StatusCode::NOT_FOUND, json!({"message": CANARY})));
    let error = refusal(
        clone_config_over(&source, &repo_config, &github_only(), TEN_MINUTES, github).await,
    );
    assert_eq!(error.error_type, ErrorType::Value);
    assert!(
        error
            .message
            .contains("the GitHub App is not installed on 'o/app-not-installed'"),
        "{}",
        error.message
    );
}

#[tokio::test]
async fn an_app_without_the_permission_names_contents_read() {
    let source = app_source("o/app-no-permission", &json!({}));
    let repo_config = source.repo_config().expect("maps");
    let github = FakeGitHub::new(|request| {
        if request.url().path().ends_with("/installation") {
            (StatusCode::OK, json!({"id": 78}))
        } else {
            (StatusCode::FORBIDDEN, json!({"message": CANARY}))
        }
    });
    let error = refusal(
        clone_config_over(&source, &repo_config, &github_only(), TEN_MINUTES, github).await,
    );
    assert!(
        error.message.contains("lacks a permission")
            && error
                .message
                .contains("Contents (read) and Metadata (read)"),
        "{}",
        error.message
    );
}

#[tokio::test]
async fn a_host_off_the_allowlist_is_refused_before_any_request() {
    let source = app_source("o/app-egress", &json!({}));
    let repo_config = source.repo_config().expect("maps");
    let github = FakeGitHub::new(installed);
    let error = refusal(
        clone_config_over(
            &source,
            &repo_config,
            &EgressPolicy::parse(Some("gitlab.com")),
            TEN_MINUTES,
            github.clone(),
        )
        .await,
    );
    assert_eq!(github.lines(), Vec::<String>::new(), "nothing is sent");
    assert!(error.message.contains("allowlist"), "{}", error.message);
}

#[tokio::test]
async fn a_token_beside_the_app_is_used_as_before() {
    let source = app_source("o/app-and-token", &json!({"access_token": "pat"}));
    let repo_config = source.repo_config().expect("maps");
    let github = FakeGitHub::new(installed);
    let config = clone_config_over(
        &source,
        &repo_config,
        &github_only(),
        TEN_MINUTES,
        github.clone(),
    )
    .await
    .expect("unchanged");
    assert!(!config.uses_app());
    assert_eq!(config.repo_config(), &repo_config);
    assert_eq!(github.lines(), Vec::<String>::new());
}

#[tokio::test]
async fn a_refused_clone_under_an_app_names_the_permissions() {
    let source = app_source("o/app-clone-refused", &json!({}));
    let repo_config = source.repo_config().expect("maps");
    let config = clone_config_over(
        &source,
        &repo_config,
        &github_only(),
        TEN_MINUTES,
        FakeGitHub::new(installed),
    )
    .await
    .expect("minted");
    let refused = EngineError::new(
        ErrorType::Runtime,
        "Authentication failed for repository o/app-clone-refused. Please check your access token and permissions.",
    );
    let explained = config.explain(refused.clone());
    assert!(
        explained.message.starts_with(&refused.message)
            && explained
                .message
                .contains("Contents (read) and Metadata (read)"),
        "{}",
        explained.message
    );
    assert_eq!(
        explained.error_type, refused.error_type,
        "the clone's own type"
    );
    assert_no_secret(&explained.message);
    // Not an App: the clone's own error.
    let plain = passthrough(&repo_config).explain(refused.clone());
    assert_eq!(plain.message, refused.message);
}

// The chart's usual `ELITEA_INVENTORY_GIT_ALLOWLIST: "github.com"` admits a
// github.com App source (the token request goes to api.github.com); a GitHub
// Enterprise Server source needs its own host, as its clone always did.
#[tokio::test]
async fn the_git_allowlist_decides_the_token_request_too() {
    let source = app_source(
        "o/app-ghe",
        &json!({"base_url": "https://ghe.example.com/api/v3"}),
    );
    let repo_config = source.repo_config().expect("maps");

    let github = FakeGitHub::new(installed);
    let error = refusal(
        clone_config_over(
            &source,
            &repo_config,
            &github_only(),
            TEN_MINUTES,
            github.clone(),
        )
        .await,
    );
    assert!(error.message.contains("allowlist"), "{}", error.message);
    assert_eq!(github.lines(), Vec::<String>::new(), "nothing is sent");

    let github = FakeGitHub::new(installed);
    let config = clone_config_over(
        &source,
        &repo_config,
        &EgressPolicy::parse(Some("ghe.example.com")),
        TEN_MINUTES,
        github.clone(),
    )
    .await
    .expect("a GHE token");
    assert!(config.uses_app());
    assert_eq!(
        github.lines(),
        [
            "GET /api/v3/repos/o/app-ghe/installation",
            "POST /api/v3/app/installations/77/access_tokens"
        ]
    );
    let target = clone_target(config.repo_config()).expect("a clone target");
    assert_eq!(target.url(), "https://ghe.example.com/o/app-ghe.git");
}

#[test]
fn only_the_clone_host_or_public_github_s_api_is_asked() {
    let url = |text: &str| elitea_connectors::transport::Url::parse(text).expect("a URL");
    assert!(api_host_matches(
        "github.com",
        &url("https://api.github.com")
    ));
    assert!(api_host_matches(
        "ghe.example.com",
        &url("https://GHE.example.com/api/v3")
    ));
    assert!(api_host_matches(
        "ghe.example.com:8443",
        &url("https://ghe.example.com:8443/api/v3")
    ));
    assert!(!api_host_matches(
        "github.com",
        &url("https://api.evil.example")
    ));
    assert!(!api_host_matches(
        "ghe.example.com",
        &url("https://api.github.com")
    ));
    assert!(!api_host_matches(
        "ghe.example.com",
        &url("https://ghe.example.com:8443/api/v3")
    ));
}

fn minting(minutes: i64, token: &'static str) -> Arc<FakeGitHub> {
    FakeGitHub::new(move |request| {
        if request.url().path().ends_with("/installation") {
            (StatusCode::OK, json!({"id": 79}))
        } else {
            let expires = jiff::Timestamp::now()
                .checked_add(jiff::SignedDuration::from_mins(minutes))
                .expect("a time")
                .to_string();
            (
                StatusCode::CREATED,
                json!({"token": token, "expires_at": expires}),
            )
        }
    })
}

// A clone must never start with a token that can expire before its own
// deadline: a cached token with 12 minutes left (enough for a request) is
// replaced before a 10-minute clone (which needs 10 + 5). On the code before
// this change the cached token was reused.
#[tokio::test]
async fn a_cached_token_that_would_expire_during_the_clone_is_replaced() {
    use elitea_connectors::github::client::GitHubRest;
    use elitea_connectors::github::config::GitHubToolkitConfig;

    let source = app_source("o/app-expiring", &json!({}));
    let repo_config = source.repo_config().expect("maps");
    // A toolkit request in this process cached a token with 12 minutes left.
    let settings = json!({
        "github_configuration": source.settings["github_configuration"].clone(),
        "repository": "o/app-expiring",
    });
    let config =
        GitHubToolkitConfig::parse(settings.as_object().expect("settings")).expect("config");
    let short = minting(12, "ghs_made_up_short");
    let toolkit = GitHubRest::new(config, short.clone()).expect("client");
    let cached = toolkit
        .app_git_secret()
        .await
        .expect("minted")
        .expect("an App");
    assert_eq!(cached.as_str(), "ghs_made_up_short");

    let github = minting(60, CANARY);
    let clone = clone_config_over(
        &source,
        &repo_config,
        &github_only(),
        TEN_MINUTES,
        github.clone(),
    )
    .await
    .expect("a fresh token");
    assert_eq!(
        github.lines(),
        [
            "GET /repos/o/app-expiring/installation",
            "POST /app/installations/79/access_tokens"
        ],
        "the short-lived token was not reused"
    );
    let target = clone_target(clone.repo_config()).expect("a clone target");
    assert_eq!(
        target.authorization().map(|a| a.expose().to_owned()),
        Some(CANARY_HEADER.to_owned())
    );
}

#[tokio::test]
async fn a_clone_timeout_no_token_can_cover_is_refused_before_any_request() {
    let source = app_source("o/app-long-clone", &json!({}));
    let repo_config = source.repo_config().expect("maps");
    let github = FakeGitHub::new(installed);
    let error = refusal(
        clone_config_over(
            &source,
            &repo_config,
            &github_only(),
            std::time::Duration::from_mins(46),
            github.clone(),
        )
        .await,
    );
    assert_eq!(error.error_type, ErrorType::Value);
    assert!(
        error
            .message
            .contains("ELITEA_INVENTORY_CLONE_TIMEOUT_SECONDS")
            && error.message.contains("at most 2700 s"),
        "{}",
        error.message
    );
    assert_eq!(github.lines(), Vec::<String>::new(), "nothing is sent");
    assert_eq!(
        token_lifetime(TEN_MINUTES).ok(),
        Some(std::time::Duration::from_mins(15))
    );
    assert!(token_lifetime(std::time::Duration::from_mins(45)).is_ok());
}
