//! The installation-token flow over a fake transport (no network, a throwaway
//! key). The tokens here are made-up strings; nothing real is involved.

use std::sync::{Arc, Mutex};
use std::time::Duration;

use async_trait::async_trait;
use serde_json::{Value, json};

use super::super::client::{GitHubClientErrorCode, GitHubRequestKind, GitHubRest};
use super::super::config::GitHubToolkitConfig;
use crate::transport::header::AUTHORIZATION;
use crate::transport::{
    HeaderMap, Method, Request, Response, StatusCode, Transport, TransportError,
};

pub(super) const KEY_BODY: &str = "MIIEvgIBADANBgkqhkiG9w0BAQEFAASCBKgwggSkAgEAAoIBAQDIp4UApaJQ247TbIW43Pg8S+GVMRT6qsdhbg6iSSL6a3qwH4VYLIFcw73rXtRnYrxTasyqi3JwWwDO8xay7FCPuWlyQbnjQjhBnMz3M57riwYhR69PWTL2E9m8CucL9tVtRDLoPhN2dYdTG/qd1WUxdBJEvnXovJImufpEtLihATWNfou3XQxySk8R7Od3diY/rv55YS6x1xZG536JgoZr4UAOr8NYDTE5tBqqc4AYc3LyLjW9VbKISWFlyIHtFU1YESRcUtVswJ1JFtTypQvPWuCiY39M+mv52q/BE9uoODtt19pt2Nsi2FEKjTEVmDMIkJoaAzJReqVeiW4VQkmzAgMBAAECggEAI6TukZDa5rY6BwDOOGq4hi2Moy4W5fiUdpBQdS+80PNq1gKjc2hkipATGs67uKnnfoIIXXtsFt1zpU+1ho9IOF/dhXh7hw1qZO1v07IN1xXZPuw3DkdwMBqSoT7mkE+G1mQ5DtyIJJD4OyFLQeJ4mXJfFGspEvD8nXiIJtBbw+3cMzbUJRYwTWfTxIHfkq7uuXUs1zn3hGm1Ku3WIQo/e3+y1eiecSTqJqrGGWLtZjB6689c59RI0leT6jM4tizOIQ3BkUXAetn/HRFbKZRcNFhh0e7+G6QIVTFX/wXHbLZsJWkPzHxNX2USoWqgpnmgiGZSGTbAt/CJ492NeX0K8QKBgQD4W6jcKVAjlu6SKrhVlhO8RdjYs4IC+Mi4/1eyhvCtgtPhrHxWb/5zHPrlYZrt3E5rdhvcshNkcOM9cS1MxwPCnJshs+eWnjXwkl+tWy3ceroc21xAhu9XHrPqNLuyX04YHV/B0Rg23aC+/C8aQmikq30yeLxFpTiz0jQdSDgnFwKBgQDO1BfuiMQBoDRDYfUx3NfwJXcw5AX81U625OU5aOZc5WBC3I/F4W5S5r3D3CbsiunD+JGxxEuR+xFjSinxQkT9hQ/Vjp5PX53wJ1WmGQmM/VyBlSN6htfCR/Y8ra9nuUiV1qphlTrckdy1wY2VreK/RG3QZcFRlrlv+mFWGXaTxQKBgQC/yYCHq3uQUDChPU4mAYPyAvomtdBzXQ0cF0rwuVXIl9vpTNqjoU6cNEfntM0AW/1O7OEtN3LUQHyq6Ogzfwf/VBJUH2p6nGhJA6/Q3jV3Kmrod9kwl0LiQvpqpRhA8WoMIzrcIA0T6WgFtBbnr1rBtxAyVpwFKEa2TmAiMK/0NwKBgDW7gCQmP9W0Sx+eWVcE6symzxpSgwO2XubA/JQ3nnFP3fxA1NExybmb3Hz/utUFGcohz6gBOSjJszC6Wb8l2kqKwRxYGuTAEIYNkgC+zG5mfBvmJPt2AKOmkmAdN06ZIjRbOpRzcoFPG6nUiPXz4M6T9nuHk/ugTri6sYLuxpGJAoGBALI0mlazlyncjdZYq8GNnN8HaQu6uMahky1cgJjnN5LSq8jC03gEhHwyPlFSmjKVXD0En2YyQC5dEZAtFde76EJMAqtU3ZbEDADY/0H1ajcguEPUXBtey/xQ2y5tWgsXtaF0PeIfamGlgC2pAnH72m5MbRKuM5IiUql/qXNlOreq";

type Handler = dyn Fn(&Request, usize) -> (StatusCode, Value) + Send + Sync;

struct Fake {
    handler: Box<Handler>,
    seen: Mutex<Vec<Request>>,
}

impl Fake {
    fn new(
        handler: impl Fn(&Request, usize) -> (StatusCode, Value) + Send + Sync + 'static,
    ) -> Arc<Self> {
        Arc::new(Self {
            handler: Box::new(handler),
            seen: Mutex::new(Vec::new()),
        })
    }

    fn requests(&self) -> Vec<Request> {
        self.seen.lock().expect("lock").clone()
    }

    /// `METHOD path`, one per request.
    fn lines(&self) -> Vec<String> {
        self.requests()
            .iter()
            .map(|request| format!("{} {}", request.method(), request.url().path()))
            .collect()
    }
}

#[async_trait]
impl Transport for Fake {
    async fn execute(&self, request: Request) -> Result<Response, TransportError> {
        let index = {
            let mut seen = self.seen.lock().expect("lock");
            seen.push(request.clone());
            seen.len() - 1
        };
        // Let a concurrent caller run while this request is "on the wire".
        tokio::task::yield_now().await;
        let (status, body) = (self.handler)(&request, index);
        Ok(Response::from_bytes(
            status,
            HeaderMap::new(),
            body.to_string(),
        ))
    }
}

fn in_(minutes: i64) -> String {
    (chrono::Utc::now() + chrono::Duration::minutes(minutes))
        .to_rfc3339_opts(chrono::SecondsFormat::Secs, true)
}

fn minted(token: &str, minutes: i64) -> (StatusCode, Value) {
    (
        StatusCode::CREATED,
        json!({"token": token, "expires_at": in_(minutes)}),
    )
}

/// Each test names its own repository: the token cache is process-wide.
fn rest_for(base_url: &str, repository: &str, transport: Arc<Fake>) -> GitHubRest {
    let settings = json!({
        "github_configuration": {
            "base_url": base_url,
            "app_id": "4242",
            "app_private_key": format!("-----BEGIN PRIVATE KEY-----\n{KEY_BODY}\n-----END PRIVATE KEY-----"),
        },
        "repository": repository,
        "active_branch": "main",
        "base_branch": "main",
        "selected_tools": ["get_issue"],
    });
    let config = GitHubToolkitConfig::parse(settings.as_object().expect("settings"))
        .expect("an App configuration");
    GitHubRest::new(config, transport).expect("client")
}

fn authorization(request: &Request) -> String {
    request
        .headers()
        .get(AUTHORIZATION)
        .and_then(|value| value.to_str().ok())
        .expect("an Authorization header")
        .to_owned()
}

fn is_jwt(header: &str) -> bool {
    header
        .strip_prefix("Bearer ")
        .is_some_and(|token| token.split('.').count() == 3)
}

fn happy(token: &'static str) -> Arc<Fake> {
    Fake::new(
        move |request, _| match (request.method(), request.url().path()) {
            (&Method::GET, path) if path.ends_with("/installation") => {
                (StatusCode::OK, json!({"id": 77}))
            }
            (&Method::POST, path) if path.ends_with("/installations/77/access_tokens") => {
                minted(token, 60)
            }
            _ => (StatusCode::OK, json!({"number": 1})),
        },
    )
}

#[tokio::test]
async fn an_app_reads_through_a_narrowed_installation_token() {
    let fake = happy("ghs_made_up_token");
    let rest = rest_for("https://api.github.com", "elitea/shape", fake.clone());
    let issue = rest
        .get_json(
            GitHubRequestKind::Repository,
            &["repos", "elitea", "shape", "issues", "1"],
            &[],
            4096,
        )
        .await
        .expect("a read with an App credential");
    assert_eq!(issue["number"], 1);

    assert_eq!(
        fake.lines(),
        [
            "GET /repos/elitea/shape/installation",
            "POST /app/installations/77/access_tokens",
            "GET /repos/elitea/shape/issues/1",
        ]
    );
    let requests = fake.requests();
    assert!(is_jwt(&authorization(&requests[0])));
    assert!(is_jwt(&authorization(&requests[1])));
    let body: Value = serde_json::from_slice(
        requests[1]
            .body()
            .and_then(|b| b.as_bytes())
            .expect("a body"),
    )
    .expect("json");
    assert_eq!(body, json!({"repositories": ["shape"]}));
    assert_eq!(authorization(&requests[2]), "Bearer ghs_made_up_token");
}

#[tokio::test]
async fn a_write_and_a_graphql_call_use_the_installation_token_too() {
    let fake = happy("ghs_made_up_write");
    let rest = rest_for("https://api.github.com", "elitea/writes", fake.clone());
    let reply = rest
        .send_effect(
            Method::POST,
            &["repos", "elitea", "writes", "issues"],
            &[],
            Some(&json!({"title": "t"})),
            4096,
        )
        .await
        .expect("a write");
    assert_eq!(reply.status(), StatusCode::OK);
    rest.post_graphql_json(&json!({"query": "{ viewer { login } }"}), 4096)
        .await
        .expect("graphql");
    let requests = fake.requests();
    assert_eq!(requests.len(), 4);
    assert_eq!(authorization(&requests[2]), "Bearer ghs_made_up_write");
    assert_eq!(authorization(&requests[3]), "Bearer ghs_made_up_write");
    assert_eq!(requests[3].url().path(), "/graphql");
}

#[tokio::test]
async fn the_token_is_cached_across_requests() {
    let fake = happy("ghs_made_up_cache");
    let rest = rest_for("https://api.github.com", "elitea/cache", fake.clone());
    for _ in 0..3 {
        rest.get_json(
            GitHubRequestKind::Repository,
            &["repos", "elitea", "cache", "issues", "1"],
            &[],
            4096,
        )
        .await
        .expect("read");
    }
    // A second client over the same credential and repository shares it.
    let other = rest_for("https://api.github.com", "elitea/cache", fake.clone());
    other
        .get_json(
            GitHubRequestKind::Repository,
            &["repos", "elitea", "cache", "issues", "1"],
            &[],
            4096,
        )
        .await
        .expect("read");
    let mints = fake
        .lines()
        .iter()
        .filter(|l| l.starts_with("POST"))
        .count();
    assert_eq!(mints, 1, "{:?}", fake.lines());
}

#[tokio::test]
async fn a_token_close_to_its_expiry_is_replaced() {
    let fake = Fake::new(
        |request, index| match (request.method(), request.url().path()) {
            (&Method::GET, path) if path.ends_with("/installation") => {
                (StatusCode::OK, json!({"id": 77}))
            }
            // Valid for 3 more minutes: inside the 5 minute refresh margin.
            (&Method::POST, _) => minted(&format!("ghs_made_up_{index}"), 3),
            _ => (StatusCode::OK, json!({})),
        },
    );
    let rest = rest_for("https://api.github.com", "elitea/expiry", fake.clone());
    let path = ["repos", "elitea", "expiry", "issues", "1"];
    for _ in 0..2 {
        rest.get_json(GitHubRequestKind::Repository, &path, &[], 4096)
            .await
            .expect("read");
    }
    let mints = fake
        .lines()
        .iter()
        .filter(|l| l.starts_with("POST"))
        .count();
    assert_eq!(mints, 2, "{:?}", fake.lines());
}

#[tokio::test]
async fn a_401_forgets_the_token_and_retries_once_with_a_new_one() {
    let fake = Fake::new(
        |request, index| match (request.method(), request.url().path()) {
            (&Method::GET, path) if path.ends_with("/installation") => {
                (StatusCode::OK, json!({"id": 77}))
            }
            (&Method::POST, _) => minted(&format!("ghs_made_up_{index}"), 60),
            _ if authorization(request) == "Bearer ghs_made_up_1" => (
                StatusCode::UNAUTHORIZED,
                json!({"message": "Bad credentials"}),
            ),
            _ => (StatusCode::OK, json!({"number": 1})),
        },
    );
    let rest = rest_for("https://api.github.com", "elitea/unauth", fake.clone());
    rest.get_json(
        GitHubRequestKind::Repository,
        &["repos", "elitea", "unauth", "issues", "1"],
        &[],
        4096,
    )
    .await
    .expect("the retry succeeds");
    assert_eq!(
        fake.lines(),
        [
            "GET /repos/elitea/unauth/installation",
            "POST /app/installations/77/access_tokens",
            "GET /repos/elitea/unauth/issues/1",
            "GET /repos/elitea/unauth/installation",
            "POST /app/installations/77/access_tokens",
            "GET /repos/elitea/unauth/issues/1",
        ]
    );
    let requests = fake.requests();
    assert_ne!(authorization(&requests[2]), authorization(&requests[5]));
}

#[tokio::test]
async fn a_write_refused_with_401_is_retried_once_not_forever() {
    let fake = Fake::new(
        |request, index| match (request.method(), request.url().path()) {
            (&Method::GET, path) if path.ends_with("/installation") => {
                (StatusCode::OK, json!({"id": 77}))
            }
            (&Method::POST, "/app/installations/77/access_tokens") => {
                minted(&format!("ghs_made_up_{index}"), 60)
            }
            _ => (StatusCode::UNAUTHORIZED, json!({})),
        },
    );
    let rest = rest_for("https://api.github.com", "elitea/always401", fake.clone());
    let reply = rest
        .send_effect(
            Method::POST,
            &["repos", "elitea", "always401", "issues"],
            &[],
            None,
            4096,
        )
        .await
        .expect("an answer");
    assert_eq!(reply.status(), StatusCode::UNAUTHORIZED);
    let writes = fake
        .lines()
        .iter()
        .filter(|l| l.ends_with("/issues"))
        .count();
    assert_eq!(writes, 2);
}

#[tokio::test]
async fn failures_map_without_echoing_github() {
    let cases: [(&str, u16, u16, GitHubClientErrorCode); 5] = [
        ("notinst", 404, 201, GitHubClientErrorCode::AppNotInstalled),
        ("lookup401", 401, 201, GitHubClientErrorCode::Authentication),
        ("perm", 200, 403, GitHubClientErrorCode::AppLacksPermission),
        (
            "notselected",
            200,
            422,
            GitHubClientErrorCode::AppNotInstalled,
        ),
        (
            "down",
            200,
            503,
            GitHubClientErrorCode::DependencyUnavailable,
        ),
    ];
    for (name, lookup, mint, expected) in cases {
        let fake = Fake::new(move |request, _| {
            let secret_body = json!({"message": "GITHUB-BODY-MUST-NOT-LEAK"});
            if request.method() == Method::GET {
                (
                    StatusCode::from_u16(lookup).expect("status"),
                    if lookup == 200 {
                        json!({"id": 5})
                    } else {
                        secret_body
                    },
                )
            } else {
                (StatusCode::from_u16(mint).expect("status"), secret_body)
            }
        });
        let rest = rest_for("https://api.github.com", &format!("elitea/{name}"), fake);
        let failure = rest
            .get_json(
                GitHubRequestKind::Repository,
                &["repos", "elitea", name, "issues", "1"],
                &[],
                4096,
            )
            .await
            .expect_err(name);
        assert_eq!(failure.code(), expected, "{name}");
        let shown = format!("{failure} {failure:?}");
        assert!(!shown.contains("GITHUB-BODY-MUST-NOT-LEAK"), "{shown}");
        assert!(!shown.contains(KEY_BODY), "{name}");
    }
}

#[tokio::test]
async fn the_probe_reads_the_app_and_checks_the_installation() {
    let fake = happy("ghs_made_up_probe");
    let rest = rest_for("https://api.github.com", "elitea/probe", fake.clone());
    rest.probe().await.expect("probe");
    assert_eq!(
        fake.lines(),
        [
            "GET /app",
            "GET /repos/elitea/probe/installation",
            "POST /app/installations/77/access_tokens",
        ]
    );

    let missing = Fake::new(|request, _| match request.url().path() {
        "/app" => (StatusCode::OK, json!({"id": 1})),
        _ => (StatusCode::NOT_FOUND, json!({})),
    });
    let rest = rest_for("https://api.github.com", "elitea/probe_missing", missing);
    let failure = rest.probe().await.expect_err("not installed");
    assert_eq!(failure.code(), GitHubClientErrorCode::AppNotInstalled);
    assert!(failure.to_string().contains("not installed"));
}

#[tokio::test]
async fn enterprise_server_uses_the_same_endpoints_under_its_base_url() {
    let fake = happy("ghs_made_up_ghes");
    let rest = rest_for("https://ghe.example/api/v3", "elitea/ghes", fake.clone());
    rest.get_json(
        GitHubRequestKind::Repository,
        &["repos", "elitea", "ghes", "issues", "1"],
        &[],
        4096,
    )
    .await
    .expect("read");
    assert_eq!(
        fake.lines(),
        [
            "GET /api/v3/repos/elitea/ghes/installation",
            "POST /api/v3/app/installations/77/access_tokens",
            "GET /api/v3/repos/elitea/ghes/issues/1",
        ]
    );
}

#[tokio::test]
async fn the_git_secret_is_the_installation_token() {
    let fake = happy("ghs_made_up_git");
    let rest = rest_for("https://api.github.com", "elitea/gitpush", fake);
    let secret = rest
        .app_git_secret()
        .await
        .expect("minted")
        .expect("an App");
    assert_eq!(secret.as_str(), "ghs_made_up_git");

    let plain = Fake::new(|_, _| panic!("no request may be sent"));
    let settings = json!({
        "github_configuration": {"base_url": "https://api.github.com", "access_token": "fixture"},
        "repository": "elitea/plain", "selected_tools": [],
    });
    let config =
        GitHubToolkitConfig::parse(settings.as_object().expect("settings")).expect("config");
    let rest = GitHubRest::new(config, plain).expect("client");
    assert!(rest.app_git_secret().await.expect("no error").is_none());
}

#[tokio::test]
async fn a_request_built_without_a_prepared_token_is_refused_not_sent_as_a_jwt() {
    let fake = happy("ghs_unused");
    let rest = rest_for("https://api.github.com", "elitea/unprepared", fake.clone());
    let failure = rest
        .build_request_at(
            GitHubRequestKind::Repository,
            &["repos", "elitea", "unprepared"],
            &[],
            Duration::from_secs(1),
            std::time::SystemTime::now(),
        )
        .expect_err("no token yet");
    assert_eq!(failure.code(), GitHubClientErrorCode::Authentication);
    assert_eq!(fake.lines(), [] as [String; 0]);
}

#[tokio::test]
async fn concurrent_first_calls_share_one_mint() {
    let fake = happy("ghs_made_up_flight");
    let rest = rest_for("https://api.github.com", "elitea/flight", fake.clone());
    let calls = (0..8).map(|_| rest.prepare());
    for result in futures_util::future::join_all(calls).await {
        result.expect("prepared");
    }
    let mints = fake
        .lines()
        .iter()
        .filter(|l| l.starts_with("POST"))
        .count();
    assert_eq!(mints, 1, "{:?}", fake.lines());
}

#[tokio::test]
async fn the_authenticated_user_is_not_an_app_endpoint() {
    let fake = happy("ghs_unused_user");
    let rest = rest_for("https://api.github.com", "elitea/whoami", fake.clone());
    let failure = rest
        .get_json(GitHubRequestKind::AuthenticatedUser, &[], &[], 4096)
        .await
        .expect_err("/user is refused for an App");
    assert_eq!(
        failure.code(),
        GitHubClientErrorCode::UnsupportedAuthentication
    );
}

#[tokio::test]
async fn the_probe_checks_the_installation_even_with_a_cached_token() {
    let fake = happy("ghs_made_up_recheck");
    let rest = rest_for("https://api.github.com", "elitea/recheck", fake.clone());
    rest.prepare().await.expect("cached");
    rest.probe().await.expect("probe");
    let lookups = fake
        .lines()
        .iter()
        .filter(|l| l.ends_with("/installation"))
        .count();
    assert_eq!(lookups, 2, "{:?}", fake.lines());
}

/// Mints `ghs_made_up_<minutes>m_<index>` valid for `minutes`.
fn short_lived(minutes: i64) -> Arc<Fake> {
    Fake::new(
        move |request, index| match (request.method(), request.url().path()) {
            (&Method::GET, path) if path.ends_with("/installation") => {
                (StatusCode::OK, json!({"id": 77}))
            }
            (&Method::POST, _) => minted(&format!("ghs_made_up_{minutes}m_{index}"), minutes),
            _ => (StatusCode::OK, json!({})),
        },
    )
}

fn mints(fake: &Fake) -> usize {
    fake.lines()
        .iter()
        .filter(|l| l.starts_with("POST"))
        .count()
}

// #3886: a clone holds the token for up to its deadline. A cached token with
// less than the asked lifetime left is replaced before the clone starts.
#[tokio::test]
async fn a_cached_token_without_the_asked_lifetime_is_minted_again() {
    let fake = short_lived(12);
    let rest = rest_for("https://api.github.com", "elitea/lifetime", fake.clone());
    // The default caller (a request) reuses a 12-minute token.
    let first = rest
        .app_git_secret()
        .await
        .expect("minted")
        .expect("an App");
    let again = rest
        .app_git_secret()
        .await
        .expect("cached")
        .expect("an App");
    assert_eq!(first.as_str(), again.as_str());
    assert_eq!(mints(&fake), 1, "{:?}", fake.lines());

    // A caller that needs 15 minutes gets a fresh token, not the cached one.
    let lasting = short_lived(60);
    let rest = rest_for("https://api.github.com", "elitea/lifetime", lasting.clone());
    let fresh = rest
        .app_git_secret_lasting(Duration::from_mins(15))
        .await
        .expect("minted again")
        .expect("an App");
    assert_ne!(fresh.as_str(), first.as_str());
    assert_eq!(mints(&lasting), 1, "{:?}", lasting.lines());
}

#[tokio::test]
async fn a_cached_token_with_the_asked_lifetime_is_reused() {
    let fake = short_lived(60);
    let rest = rest_for("https://api.github.com", "elitea/lifetime-ok", fake.clone());
    let first = rest
        .app_git_secret()
        .await
        .expect("minted")
        .expect("an App");
    let lasting = rest
        .app_git_secret_lasting(Duration::from_mins(15))
        .await
        .expect("cached")
        .expect("an App");
    assert_eq!(first.as_str(), lasting.as_str());
    assert_eq!(mints(&fake), 1, "{:?}", fake.lines());
}

#[tokio::test]
async fn a_fresh_token_shorter_than_asked_is_refused() {
    let fake = short_lived(12);
    let rest = rest_for(
        "https://api.github.com",
        "elitea/lifetime-short",
        fake.clone(),
    );
    let Err(failure) = rest.app_git_secret_lasting(Duration::from_mins(15)).await else {
        panic!("refused");
    };
    assert_eq!(failure.code(), GitHubClientErrorCode::InvalidResponse);
}

#[tokio::test]
async fn a_lifetime_no_token_has_is_refused_before_any_request() {
    let fake = Fake::new(|_, _| panic!("no request may be sent"));
    let rest = rest_for("https://api.github.com", "elitea/lifetime-long", fake);
    let Err(failure) = rest
        .app_git_secret_lasting(super::MAX_MIN_TTL + Duration::from_secs(1))
        .await
    else {
        panic!("refused");
    };
    assert_eq!(failure.code(), GitHubClientErrorCode::InvalidConfiguration);
}

// ----- a call that names another repository (#3886) -----------------------------------

/// Two installations: `elitea/home-*` is installation 77, `partner/*` is 88,
/// and `stranger/*` has none (404). Each mint answers its own token; the
/// token value carries a canary so a leak into an error is visible.
fn two_installations(tag: &'static str) -> Arc<Fake> {
    Fake::new(
        move |request, _| match (request.method(), request.url().path()) {
            (&Method::GET, path)
                if path.starts_with("/repos/elitea/") && path.ends_with("/installation") =>
            {
                (StatusCode::OK, json!({"id": 77}))
            }
            (&Method::GET, path)
                if path.starts_with("/repos/partner/") && path.ends_with("/installation") =>
            {
                (
                    StatusCode::OK,
                    json!({"id": 88, "repository_selection": "selected"}),
                )
            }
            // An installation on every repository of the account.
            (&Method::GET, path)
                if path.starts_with("/repos/everything/") && path.ends_with("/installation") =>
            {
                (
                    StatusCode::OK,
                    json!({"id": 99, "repository_selection": "all"}),
                )
            }
            (&Method::POST, "/app/installations/99/access_tokens") => {
                minted(&format!("ghs_everything_{tag}_CANARY"), 60)
            }
            (&Method::GET, path) if path.ends_with("/installation") => (
                StatusCode::NOT_FOUND,
                json!({"message": "GITHUB-BODY-MUST-NOT-LEAK"}),
            ),
            (&Method::POST, "/app/installations/77/access_tokens") => {
                minted(&format!("ghs_home_{tag}_CANARY"), 60)
            }
            (&Method::POST, "/app/installations/88/access_tokens") => {
                minted(&format!("ghs_partner_{tag}_CANARY"), 60)
            }
            _ => (StatusCode::OK, json!({"number": 1})),
        },
    )
}

fn mint_body(request: &Request) -> Value {
    serde_json::from_slice(request.body().and_then(|b| b.as_bytes()).expect("a body"))
        .expect("json")
}

/// A read of another repository mints from THAT repository's installation,
/// narrowed to it, and never presents the toolkit repository's token; the
/// toolkit repository keeps its own token.
#[tokio::test]
async fn a_call_naming_another_repository_uses_a_token_for_that_repository() {
    let fake = two_installations("cross");
    let rest = rest_for("https://api.github.com", "elitea/home-cross", fake.clone());
    rest.get_json(
        GitHubRequestKind::Repository,
        &["repos", "elitea", "home-cross", "issues", "1"],
        &[],
        4096,
    )
    .await
    .expect("the toolkit's own repository");
    rest.get_json(
        GitHubRequestKind::Repository,
        &["repos", "partner", "elsewhere-cross", "issues", "1"],
        &[],
        4096,
    )
    .await
    .expect("another repository the App is installed on");
    let reply = rest
        .send_effect(
            Method::POST,
            &[
                "repos",
                "partner",
                "elsewhere-cross",
                "issues",
                "1",
                "comments",
            ],
            &[],
            Some(&json!({"body": "b"})),
            4096,
        )
        .await
        .expect("a write to the other repository");
    assert_eq!(reply.status(), StatusCode::OK);

    assert_eq!(
        fake.lines(),
        [
            "GET /repos/elitea/home-cross/installation",
            "POST /app/installations/77/access_tokens",
            "GET /repos/elitea/home-cross/issues/1",
            "GET /repos/partner/elsewhere-cross/installation",
            "POST /app/installations/88/access_tokens",
            "GET /repos/partner/elsewhere-cross/issues/1",
            "POST /repos/partner/elsewhere-cross/issues/1/comments",
        ]
    );
    let requests = fake.requests();
    assert_eq!(
        mint_body(&requests[1]),
        json!({"repositories": ["home-cross"]})
    );
    assert_eq!(
        mint_body(&requests[4]),
        json!({"repositories": ["elsewhere-cross"]})
    );
    assert_eq!(authorization(&requests[2]), "Bearer ghs_home_cross_CANARY");
    assert_eq!(
        authorization(&requests[5]),
        "Bearer ghs_partner_cross_CANARY"
    );
    assert_eq!(
        authorization(&requests[6]),
        "Bearer ghs_partner_cross_CANARY"
    );
}

/// A repository the App is not installed on is refused as `AppNotInstalled`
/// before any request for it is sent, and neither token nor GitHub's body
/// is in the error.
#[tokio::test]
async fn a_call_naming_an_uncovered_repository_is_refused_without_leaking() {
    let fake = two_installations("refused");
    let rest = rest_for(
        "https://api.github.com",
        "elitea/home-refused",
        fake.clone(),
    );
    rest.get_json(
        GitHubRequestKind::Repository,
        &["repos", "elitea", "home-refused", "issues", "1"],
        &[],
        4096,
    )
    .await
    .expect("the toolkit's own repository");
    let read = rest
        .get_json(
            GitHubRequestKind::Repository,
            &["repos", "stranger", "secret-refused", "issues", "1"],
            &[],
            4096,
        )
        .await
        .expect_err("no installation covers it");
    let write = rest
        .send_effect(
            Method::POST,
            &["repos", "stranger", "secret-refused", "issues"],
            &[],
            Some(&json!({"title": "t"})),
            4096,
        )
        .await
        .expect_err("no installation covers it");
    for failure in [read, write] {
        assert_eq!(failure.code(), GitHubClientErrorCode::AppNotInstalled);
        let shown = format!("{failure} {failure:?}");
        assert!(!shown.contains("CANARY"), "{shown}");
        assert!(!shown.contains("GITHUB-BODY-MUST-NOT-LEAK"), "{shown}");
    }
    assert!(
        fake.lines().iter().all(|line| !line
            .starts_with("GET /repos/stranger/secret-refused/issues")
            && !line.starts_with("POST /repos/stranger/")),
        "{:?}",
        fake.lines()
    );
}

/// A search scoped to another repository (`repo:` in the query, no
/// repository in the path) is authorized for that repository.
#[tokio::test]
async fn a_search_scoped_to_another_repository_uses_its_token() {
    let fake = two_installations("search");
    let rest = rest_for("https://api.github.com", "elitea/home-search", fake.clone());
    rest.get_json_in(
        "partner/elsewhere-search",
        GitHubRequestKind::Repository,
        &["search", "issues"],
        &[("q", "repo:partner/elsewhere-search bug".to_owned())],
        4096,
    )
    .await
    .expect("a scoped search");
    let requests = fake.requests();
    assert_eq!(
        fake.lines(),
        [
            "GET /repos/partner/elsewhere-search/installation",
            "POST /app/installations/88/access_tokens",
            "GET /search/issues",
        ]
    );
    assert_eq!(
        authorization(&requests[2]),
        "Bearer ghs_partner_search_CANARY"
    );
}

/// An installation on ALL of an account's repositories serves the
/// configured repository, but never another one: the repositories a call
/// can name are the ones an operator selected.
#[tokio::test]
async fn another_repository_from_an_all_repositories_installation_is_refused() {
    let fake = two_installations("all");
    let own = rest_for(
        "https://api.github.com",
        "everything/home-all",
        fake.clone(),
    );
    own.get_json(
        GitHubRequestKind::Repository,
        &["repos", "everything", "home-all", "issues", "1"],
        &[],
        4096,
    )
    .await
    .expect("the configured repository of an all-repositories installation");
    let other = rest_for("https://api.github.com", "elitea/home-all", fake.clone());
    let failure = other
        .get_json(
            GitHubRequestKind::Repository,
            &["repos", "everything", "secret-all", "issues", "1"],
            &[],
            4096,
        )
        .await
        .expect_err("not a selected repository");
    assert_eq!(failure.code(), GitHubClientErrorCode::AppNotInstalled);
    assert_eq!(
        fake.lines()
            .into_iter()
            .filter(|line| line.contains("secret-all"))
            .collect::<Vec<_>>(),
        ["GET /repos/everything/secret-all/installation"]
    );
}

/// A refusal is remembered: a second call for the same uncovered repository
/// within the refusal window asks GitHub nothing; forgetting it (as the
/// probe does) asks again.
#[tokio::test]
async fn a_refused_repository_is_not_asked_again_within_the_window() {
    let fake = two_installations("negative");
    let rest = rest_for(
        "https://api.github.com",
        "elitea/home-negative",
        fake.clone(),
    );
    for _ in 0..3 {
        let failure = rest
            .get_json(
                GitHubRequestKind::Repository,
                &["repos", "stranger", "x-negative", "issues", "1"],
                &[],
                4096,
            )
            .await
            .expect_err("uncovered");
        assert_eq!(failure.code(), GitHubClientErrorCode::AppNotInstalled);
    }
    assert_eq!(
        fake.lines(),
        ["GET /repos/stranger/x-negative/installation"]
    );
    rest.forget_installation_token_for("stranger/x-negative");
    let _ = rest
        .get_json(
            GitHubRequestKind::Repository,
            &["repos", "stranger", "x-negative", "issues", "1"],
            &[],
            4096,
        )
        .await;
    assert_eq!(fake.lines().len(), 2, "{:?}", fake.lines());
}
