//! Issue #2284: `get_issue` returns a window of the comment thread and says
//! where to read on. The fixture is a recorded-shape GitHub issue whose
//! comments are served page by page, as `per_page` and `page` ask.

use std::sync::{Arc, Mutex};

use async_trait::async_trait;
use bytes::Bytes;
use serde_json::{Value, json};

use elitea_connectors::transport::{
    HeaderMap, Request, Response, ResponseBody, StatusCode, Transport, TransportError,
};

use super::families::github::client::{GitHubApi, GitHubClient};
use super::families::github::config::GitHubToolkitConfig;

const ISSUE: &str = "/api/v3/repos/EliteaAI/elitea-platform/issues/7";

struct Thread {
    bodies: Vec<String>,
    seen: Mutex<Vec<String>>,
}

struct Whole(Option<Bytes>);

#[async_trait]
impl ResponseBody for Whole {
    async fn chunk(&mut self) -> Result<Option<Bytes>, TransportError> {
        Ok(self.0.take())
    }
}

fn comment(index: usize, body: &str) -> Value {
    json!({
        "body": body,
        "user": {"login": "octocat"},
        "created_at": "2026-08-18T10:00:00Z",
        "html_url": format!("https://github.example.test/EliteaAI/elitea-platform/issues/7#issuecomment-{index}"),
        "author_association": "MEMBER",
        "id": index
    })
}

#[async_trait]
impl Transport for Thread {
    async fn execute(&self, request: Request) -> Result<Response, TransportError> {
        let path = request.url().path().to_owned();
        let query: Vec<(String, String)> = request
            .url()
            .query_pairs()
            .map(|(key, value)| (key.into_owned(), value.into_owned()))
            .collect();
        let page: usize = query
            .iter()
            .find(|(key, _)| key == "page")
            .and_then(|(_, value)| value.parse().ok())
            .unwrap_or(1);
        self.seen
            .lock()
            .expect("seen")
            .push(format!("{path}?page={page}"));
        let body = if path == ISSUE {
            json!({
                "number": 7,
                "title": "A long thread",
                "body": "text",
                "state": "open",
                "html_url": "https://github.example.test/EliteaAI/elitea-platform/issues/7",
                "created_at": "2026-08-18T10:00:00Z",
                "updated_at": "2026-08-18T11:00:00Z",
                "comments": self.bodies.len(),
                "labels": [],
                "assignees": []
            })
        } else if path == format!("{ISSUE}/comments") {
            Value::Array(
                self.bodies
                    .iter()
                    .enumerate()
                    .skip((page - 1) * 30)
                    .take(30)
                    .map(|(index, body)| comment(index, body))
                    .collect(),
            )
        } else {
            return Ok(Response::new(
                StatusCode::NOT_FOUND,
                HeaderMap::new(),
                Box::new(Whole(Some(Bytes::from_static(b"{}")))),
            ));
        };
        Ok(Response::new(
            StatusCode::OK,
            HeaderMap::new(),
            Box::new(Whole(Some(Bytes::from(
                serde_json::to_vec(&body).expect("body"),
            )))),
        ))
    }
}

fn thread(count: usize) -> (Arc<dyn GitHubApi>, Arc<Thread>) {
    thread_of((0..count).map(|index| format!("c{index}")).collect())
}

fn thread_of(bodies: Vec<String>) -> (Arc<dyn GitHubApi>, Arc<Thread>) {
    let config = GitHubToolkitConfig::parse(
        json!({
            "github_configuration": {
                "base_url": "https://github.example.test/api/v3/",
                "access_token": "fixture-token"
            },
            "repository": "https://github.example.test/EliteaAI/elitea-platform.git",
            "active_branch": "main",
            "base_branch": "main",
            "selected_tools": ["get_issue"],
            "embedding_model": null
        })
        .as_object()
        .expect("settings"),
    )
    .expect("config");
    let transport = Arc::new(Thread {
        bodies,
        seen: Mutex::new(Vec::new()),
    });
    let client = GitHubClient::test_with_transport(config, transport.clone()).expect("client");
    (Arc::new(client), transport)
}

fn bodies(issue: &Value) -> Vec<&str> {
    issue["comments"]
        .as_array()
        .expect("comments")
        .iter()
        .map(|comment| comment["body"].as_str().expect("body"))
        .collect()
}

#[tokio::test]
async fn the_first_window_holds_thirty_comments_and_names_the_next_offset() {
    let (api, _) = thread(45);
    let issue = api.get_issue(7, 0, None).await.expect("issue");
    assert_eq!(issue["comments_total"], 45);
    let held = bodies(&issue);
    assert_eq!((held.len(), held[0], held[29]), (30, "c0", "c29"));
    assert_eq!(issue["comments"][0]["user"], "octocat");
    assert_eq!(
        issue["comments"][0]["created_at"],
        "2026-08-18T10:00:00+00:00"
    );
    assert_eq!(issue["comments"][0]["author_association"], "MEMBER");
    assert_eq!(
        issue["comments_note"],
        "Showing comments 1-30 of 45. For the next ones call get_issue with comments_offset=30."
    );
}

#[tokio::test]
async fn the_last_window_has_no_note() {
    let (api, _) = thread(45);
    let issue = api.get_issue(7, 40, None).await.expect("issue");
    assert_eq!(bodies(&issue), ["c40", "c41", "c42", "c43", "c44"]);
    assert!(issue.get("comments_note").is_none(), "{issue}");
}

#[tokio::test]
async fn an_offset_inside_a_page_reads_the_tail_of_it_and_the_head_of_the_next() {
    let (api, transport) = thread(100);
    let issue = api.get_issue(7, 20, None).await.expect("issue");
    let held = bodies(&issue);
    assert_eq!((held.len(), held[0], held[29]), (30, "c20", "c49"));
    assert!(
        issue["comments_note"]
            .as_str()
            .expect("note")
            .starts_with("Showing comments 21-50 of 100."),
        "{issue}"
    );
    let seen = transport.seen.lock().expect("seen");
    assert!(seen.iter().any(|path| path.ends_with("/comments?page=1")));
    assert!(seen.iter().any(|path| path.ends_with("/comments?page=2")));
}

#[tokio::test]
async fn an_offset_past_the_thread_says_so() {
    let (api, _) = thread(45);
    let issue = api.get_issue(7, 90, None).await.expect("issue");
    assert_eq!(bodies(&issue), [] as [&str; 0]);
    assert_eq!(
        issue["comments_note"],
        "No comments returned at the offset requested (90); the issue reports 45. Retry below 45."
    );
}

#[tokio::test]
async fn an_issue_without_comments_reads_no_comment_page() {
    let (api, transport) = thread(0);
    let issue = api.get_issue(7, 0, None).await.expect("issue");
    assert_eq!(issue["comments"], json!([]));
    assert_eq!(issue["comments_total"], 0);
    assert!(issue.get("comments_note").is_none());
    assert_eq!(transport.seen.lock().expect("seen").len(), 1);
}

#[tokio::test]
async fn long_comments_cut_the_window_instead_of_failing_the_call() {
    let (api, _) = thread_of((0..30).map(|_| "x".repeat(100_000)).collect());
    let issue = api.get_issue(7, 0, None).await.expect("a cut window");
    assert_eq!(issue["comments"].as_array().expect("comments").len(), 1);
    assert_eq!(issue["comments_total"], 30);
    assert!(
        issue["comments_note"]
            .as_str()
            .expect("note")
            .contains("comments_offset=1"),
        "{issue}"
    );
}
