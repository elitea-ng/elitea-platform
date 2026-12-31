//! The GitHub family's factory additions against the scripted fake GitHub of
//! `github_writes_tests.rs` (the real client, request builder and status
//! mapping; only the network is replaced):
//!
//! * #3871, the CI feedback reads: check runs and the combined status of a
//!   ref, a pull request's reviews and inline review comments, each on
//!   recorded GitHub JSON;
//! * #3870, `create_pull_request`'s `draft` flag and the toolkit's
//!   always-draft setting, which overrules `draft=false`;
//! * milestones: `list_milestones`, `create_milestone`, `update_milestone`
//!   and the `milestone` argument of `create_issue` and `update_issue`.

use std::sync::Arc;

use adk_core::{Tool, ToolContext};
use serde_json::{Map, Value, json};

use super::families::github::config::GitHubToolkitConfig;
use super::families::github::tools::{CI_FEEDBACK_TOOLS, MILESTONE_TOOLS};
use super::families::github::writes::open_pull_request_from_branch;
use super::github_writes_tests::{Rig, Script, body_of, context, rig, rig_with_settings, settings};
use crate::tool_category::{ToolCategory, declared_category, tool_category};

const SHA: &str = "6dcb09b5b57875f334f61aebed695e2e4193db5e";

impl Rig {
    async fn try_call(&self, name: &str, arguments: Value) -> adk_core::Result<Value> {
        let tool = self.tool(name);
        let context: Arc<dyn ToolContext> = context();
        tool.execute(context, arguments).await
    }

    fn tool(&self, name: &str) -> &Arc<dyn Tool> {
        self.tools
            .iter()
            .find(|tool| tool.name() == name)
            .unwrap_or_else(|| panic!("no tool {name}"))
    }
}

fn always_draft_settings(value: Value) -> Map<String, Value> {
    let mut settings = settings(&[]);
    settings.insert("always_draft_pull_requests".to_owned(), value);
    settings
}

// ----- classification (#3871) ----------------------------------------------------

#[tokio::test]
async fn the_ci_feedback_tools_are_reads_and_never_writes_or_sends() {
    let script = Arc::new(Script::default());
    let rig = rig(&script).await;
    for name in CI_FEEDBACK_TOOLS {
        let tool = rig.tool(name);
        assert!(tool.is_read_only(), "{name}");
        assert!(tool.is_concurrency_safe(), "{name}");
        // The category contract (ADR-0041 decision 5) names each one `read`;
        // an undeclared tool would be `write` and need approval.
        let category = declared_category("github", name);
        assert_eq!(category, Some(ToolCategory::Read), "{name}");
        assert!(
            !matches!(
                category,
                Some(ToolCategory::Write | ToolCategory::ExternalSend)
            ),
            "{name}"
        );
        let schema = tool.parameters_schema().expect("schema");
        assert_eq!(schema["additionalProperties"], false, "{name}");
    }
    assert!(script.hits().is_empty(), "building tools sends nothing");
}

// ----- get_check_runs_for_ref ----------------------------------------------------

fn check_run(id: u64, name: &str, conclusion: &Value, summary: &str) -> Value {
    // Trimmed from a real `GET /commits/{ref}/check-runs` answer.
    json!({
        "id": id,
        "head_sha": SHA,
        "node_id": "CR_kwDOAbc",
        "external_id": "",
        "url": format!("https://github.example.test/api/v3/repos/EliteaAI/elitea-platform/check-runs/{id}"),
        "html_url": format!("https://github.example.test/EliteaAI/elitea-platform/actions/runs/42/job/{id}"),
        "details_url": format!("https://github.example.test/EliteaAI/elitea-platform/actions/runs/42/job/{id}"),
        "status": "completed",
        "conclusion": conclusion,
        "started_at": "2026-12-17T10:00:00Z",
        "completed_at": "2026-12-17T10:04:12Z",
        "output": {
            "title": format!("{name} result"),
            "summary": summary,
            "text": "the full log text is never projected",
            "annotations_count": 2,
            "annotations_url": "https://github.example.test/api/v3/repos/x/check-runs/1/annotations"
        },
        "name": name,
        "check_suite": {"id": 99},
        "app": {"id": 15368, "slug": "github-actions", "name": "GitHub Actions", "owner": {"login": "github"}},
        "pull_requests": []
    })
}

#[tokio::test]
async fn check_runs_of_a_branch_are_one_projected_page_with_its_filters() {
    let script = Arc::new(Script::default());
    script.json(
        "GET",
        "/commits/feature%2Fci/check-runs",
        200,
        json!({
            "total_count": 3,
            "check_runs": [
                check_run(11, "CI / fast-gate", &json!("failure"), "2 tests failed\n\n- a\n- b\u{0007}"),
                check_run(12, "CI / lint", &Value::Null, "")
            ]
        }),
    );
    let rig = rig(&script).await;
    let answer = rig
        .call(
            "get_check_runs_for_ref",
            json!({"ref": "feature/ci", "check_name": "CI / fast-gate", "status": "completed", "max_count": 2}),
        )
        .await;
    assert_eq!(
        answer,
        json!({
            "repository": "EliteaAI/elitea-platform",
            "ref": "feature/ci",
            "total_count": 3,
            "page": 1,
            "count": 2,
            "next_page": 2,
            "check_runs": [
                {
                    "id": 11, "name": "CI / fast-gate", "status": "completed", "conclusion": "failure",
                    "started_at": "2026-12-17T10:00:00+00:00", "completed_at": "2026-12-17T10:04:12+00:00",
                    "head_sha": SHA, "app": "github-actions",
                    "url": "https://github.example.test/EliteaAI/elitea-platform/actions/runs/42/job/11",
                    "details_url": "https://github.example.test/EliteaAI/elitea-platform/actions/runs/42/job/11",
                    "title": "CI / fast-gate result",
                    // Line breaks stay; the bell is dropped.
                    "summary": "2 tests failed\n\n- a\n- b",
                    "annotations_count": 2
                },
                {
                    "id": 12, "name": "CI / lint", "status": "completed", "conclusion": null,
                    "started_at": "2026-12-17T10:00:00+00:00", "completed_at": "2026-12-17T10:04:12+00:00",
                    "head_sha": SHA, "app": "github-actions",
                    "url": "https://github.example.test/EliteaAI/elitea-platform/actions/runs/42/job/12",
                    "details_url": "https://github.example.test/EliteaAI/elitea-platform/actions/runs/42/job/12",
                    "title": "CI / lint result", "summary": "", "annotations_count": 2
                }
            ]
        })
    );
    assert!(!answer.to_string().contains("full log text"));
    let hits = script.hits();
    assert_eq!(hits.len(), 1);
    assert_eq!(hits[0].method, "GET");
    assert_eq!(
        hits[0].query,
        "per_page=2&page=1&check_name=CI+%2F+fast-gate&status=completed"
    );
}

#[tokio::test]
async fn check_runs_skip_a_bad_run_cut_a_long_summary_and_name_another_repository() {
    let script = Arc::new(Script::default());
    let mut broken = check_run(13, "bad", &json!("success"), "ok");
    broken["name"] = json!("bad\u{0000}name");
    let long = "x".repeat(5_000);
    script.json(
        "GET",
        "/commits/v1.2.0/check-runs",
        200,
        json!({
            "total_count": 3,
            "check_runs": [broken, {"name": "no id"}, check_run(14, "long", &json!("success"), &long)]
        }),
    );
    let rig = rig(&script).await;
    let answer = rig
        .call("get_check_runs_for_ref", json!({"ref": "v1.2.0"}))
        .await;
    assert_eq!(answer["count"], 1);
    assert_eq!(answer["skipped"], 2);
    assert_eq!(answer["next_page"], Value::Null);
    let run = &answer["check_runs"][0];
    assert_eq!(run["summary"].as_str().map(str::len), Some(4_096));
    assert_eq!(run["summary_truncated"], true);
    assert_eq!(script.hits()[0].query, "per_page=100&page=1");

    // Another repository, named per call.
    let script = Arc::new(Script::default());
    script.json_at(
        "GET",
        &format!("/repos/EliteaAI/other/commits/{SHA}/check-runs"),
        200,
        json!({"total_count": 0, "check_runs": []}),
    );
    let rig = self::rig(&script).await;
    let answer = rig
        .call(
            "get_check_runs_for_ref",
            json!({"ref": SHA, "repo_name": "EliteaAI/other", "page": 2, "max_count": 10}),
        )
        .await;
    assert_eq!(answer["repository"], "EliteaAI/other");
    assert_eq!(answer["count"], 0);
    assert_eq!(script.hits()[0].query, "per_page=10&page=2");
}

// ----- get_combined_status_for_ref --------------------------------------------------

#[tokio::test]
async fn the_combined_status_is_the_state_and_the_latest_status_of_each_context() {
    let script = Arc::new(Script::default());
    // Trimmed from a real `GET /commits/{ref}/status` answer.
    script.json(
        "GET",
        "/commits/main/status",
        200,
        json!({
            "state": "failure",
            "sha": SHA,
            "total_count": 2,
            "statuses": [
                {
                    "url": "https://github.example.test/api/v3/repos/x/statuses/1",
                    "avatar_url": "https://github.example.test/images/ci.png",
                    "id": 1, "node_id": "SC_1",
                    "state": "failure",
                    "description": "Build #77 failed",
                    "target_url": "https://ci.example.test/builds/77",
                    "context": "ci/jenkins",
                    "created_at": "2026-12-17T09:00:00Z",
                    "updated_at": "2026-12-17T09:05:00Z",
                    "creator": {"login": "jenkins-bot"}
                },
                {
                    "id": 2, "state": "success", "description": null, "target_url": null,
                    "context": "security/scan",
                    "created_at": "2026-12-17T09:00:00Z", "updated_at": "2026-12-17T09:01:00Z"
                }
            ],
            "repository": {"full_name": "EliteaAI/elitea-platform"},
            "commit_url": "https://github.example.test/api/v3/repos/x/commits/1"
        }),
    );
    let rig = rig(&script).await;
    let answer = rig
        .call("get_combined_status_for_ref", json!({"ref": "main"}))
        .await;
    assert_eq!(
        answer,
        json!({
            "repository": "EliteaAI/elitea-platform",
            "ref": "main",
            "state": "failure",
            "sha": SHA,
            "total_count": 2,
            "page": 1,
            "count": 2,
            "next_page": null,
            "statuses": [
                {"context": "ci/jenkins", "state": "failure", "description": "Build #77 failed",
                 "target_url": "https://ci.example.test/builds/77",
                 "created_at": "2026-12-17T09:00:00+00:00", "updated_at": "2026-12-17T09:05:00+00:00"},
                {"context": "security/scan", "state": "success", "description": null, "target_url": null,
                 "created_at": "2026-12-17T09:00:00+00:00", "updated_at": "2026-12-17T09:01:00+00:00"}
            ]
        })
    );
    assert_eq!(script.hits()[0].query, "per_page=100&page=1");
}

// ----- list_pull_request_reviews ------------------------------------------------------

fn review(id: u64, login: &str, state: &str, body: &str) -> Value {
    // Trimmed from a real `GET /pulls/{n}/reviews` answer.
    json!({
        "id": id,
        "node_id": "PRR_kwDOAbc",
        "user": {"login": login, "id": 1, "type": "User"},
        "body": body,
        "state": state,
        "html_url": format!("https://github.example.test/EliteaAI/elitea-platform/pull/12#pullrequestreview-{id}"),
        "pull_request_url": "https://github.example.test/api/v3/repos/EliteaAI/elitea-platform/pulls/12",
        "author_association": "MEMBER",
        "_links": {"html": {"href": "x"}},
        "submitted_at": "2026-12-17T11:00:00Z",
        "commit_id": SHA
    })
}

#[tokio::test]
async fn pull_request_reviews_are_one_page_with_reviewer_state_and_body() {
    let script = Arc::new(Script::default());
    let mut ghost = review(503, "x", "COMMENTED", "");
    ghost["user"] = Value::Null;
    script.json(
        "GET",
        "/pulls/12/reviews",
        200,
        json!([
            review(
                501,
                "alice",
                "CHANGES_REQUESTED",
                "Please add a test.\r\nThanks"
            ),
            review(502, "bob", "APPROVED", ""),
            ghost
        ]),
    );
    let rig = rig(&script).await;
    let answer = rig
        .call(
            "list_pull_request_reviews",
            json!({"pr_number": 12, "max_count": 3}),
        )
        .await;
    assert_eq!(answer["repository"], "EliteaAI/elitea-platform");
    assert_eq!(answer["pr_number"], 12);
    assert_eq!(answer["count"], 3);
    // A full page may have a next one.
    assert_eq!(answer["next_page"], 2);
    assert_eq!(
        answer["reviews"][0],
        json!({
            "id": 501, "user": "alice", "state": "CHANGES_REQUESTED",
            "body": "Please add a test.\r\nThanks",
            "submitted_at": "2026-12-17T11:00:00+00:00", "commit_id": SHA,
            "author_association": "MEMBER",
            "url": "https://github.example.test/EliteaAI/elitea-platform/pull/12#pullrequestreview-501"
        })
    );
    // A deleted account is null, not a failure.
    assert_eq!(answer["reviews"][2]["user"], Value::Null);
    assert_eq!(script.hits()[0].query, "per_page=3&page=1");
}

#[tokio::test]
async fn a_long_review_body_is_cut_and_a_missing_pull_request_is_an_error() {
    let script = Arc::new(Script::default());
    script.json(
        "GET",
        "/pulls/12/reviews",
        200,
        json!([review(501, "alice", "COMMENTED", &"y".repeat(20_000))]),
    );
    script.json(
        "GET",
        "/pulls/404/reviews",
        404,
        json!({"message": "Not Found"}),
    );
    let rig = rig(&script).await;
    let answer = rig
        .call("list_pull_request_reviews", json!({"pr_number": 12}))
        .await;
    assert_eq!(answer["next_page"], Value::Null);
    let first = &answer["reviews"][0];
    assert_eq!(first["body"].as_str().map(str::len), Some(16 * 1_024));
    assert_eq!(first["body_truncated"], true);
    let missing = rig
        .try_call("list_pull_request_reviews", json!({"pr_number": 404}))
        .await
        .expect_err("a missing pull request");
    assert!(missing.to_string().contains("not found"), "{missing}");
}

// ----- list_pull_request_review_comments ------------------------------------------------

fn review_comment(id: u64, reply_to: Option<u64>, body: &str) -> Value {
    // Trimmed from a real `GET /pulls/{n}/comments` answer.
    json!({
        "url": format!("https://github.example.test/api/v3/repos/EliteaAI/elitea-platform/pulls/comments/{id}"),
        "pull_request_review_id": 501,
        "id": id,
        "node_id": "PRRC_kwDOAbc",
        "diff_hunk": "@@ -10,6 +10,8 @@ fn main() {\n     let a = 1;\n+    let b = 2;",
        "path": "src/main.rs",
        "commit_id": SHA,
        "original_commit_id": SHA,
        "user": {"login": "alice", "id": 1},
        "body": body,
        "created_at": "2026-12-17T11:00:00Z",
        "updated_at": "2026-12-17T11:02:00Z",
        "html_url": format!("https://github.example.test/EliteaAI/elitea-platform/pull/12#discussion_r{id}"),
        "author_association": "MEMBER",
        "start_line": null,
        "original_start_line": null,
        "start_side": null,
        "line": 12,
        "original_line": 12,
        "side": "RIGHT",
        "in_reply_to_id": reply_to,
        "subject_type": "line"
    })
}

#[tokio::test]
async fn review_comments_carry_the_file_line_hunk_and_thread() {
    let script = Arc::new(Script::default());
    script.json(
        "GET",
        "/pulls/12/comments",
        200,
        json!([
            review_comment(9001, None, "Use `?` here."),
            review_comment(9002, Some(9001), "Done.")
        ]),
    );
    let rig = rig(&script).await;
    let answer = rig
        .call(
            "list_pull_request_review_comments",
            json!({"pr_number": 12, "page": 3, "max_count": 50, "repo_name": null}),
        )
        .await;
    assert_eq!(answer["count"], 2);
    assert_eq!(answer["page"], 3);
    assert_eq!(answer["next_page"], Value::Null);
    assert_eq!(
        answer["comments"][1],
        json!({
            "id": 9002, "review_id": 501, "in_reply_to_id": 9001, "user": "alice",
            "path": "src/main.rs", "line": 12, "start_line": null, "original_line": 12,
            "side": "RIGHT", "commit_id": SHA, "body": "Done.",
            "diff_hunk": "@@ -10,6 +10,8 @@ fn main() {\n     let a = 1;\n+    let b = 2;",
            "created_at": "2026-12-17T11:00:00+00:00", "updated_at": "2026-12-17T11:02:00+00:00",
            "url": "https://github.example.test/EliteaAI/elitea-platform/pull/12#discussion_r9002"
        })
    );
    assert_eq!(script.hits()[0].query, "per_page=50&page=3");
}

#[tokio::test]
async fn review_comments_past_the_output_budget_are_counted_not_failed() {
    let script = Arc::new(Script::default());
    let comments: Vec<Value> = (1..=100)
        .map(|id| review_comment(id, None, &"z".repeat(16 * 1_024)))
        .collect();
    script.json("GET", "/pulls/12/comments", 200, Value::Array(comments));
    let rig = rig(&script).await;
    let answer = rig
        .call(
            "list_pull_request_review_comments",
            json!({"pr_number": 12}),
        )
        .await;
    let count = answer["count"].as_u64().expect("count");
    let omitted = answer["omitted_for_size"].as_u64().expect("omitted");
    assert!(count > 0 && omitted > 0, "{count} {omitted}");
    assert_eq!(count + omitted, 100);
    assert!(answer.to_string().chars().count() <= 200_000);
    // The next page at this size would skip the omitted entries: `resume`
    // starts right after the last one returned instead.
    assert_eq!(answer["next_page"], Value::Null);
    assert_eq!(answer["resume"], json!({"max_count": count, "page": 2}));
}

#[test]
fn resume_names_a_page_whose_boundary_is_right_after_the_last_entry() {
    use super::families::github::checks::{GitHubPage, test_resume_after};
    let page = |per_page, page| GitHubPage { per_page, page };
    // First page: the entries that fit are the new page size.
    assert_eq!(test_resume_after(page(100, 1), 9), Some((9, 2)));
    // Page 3 of 10 (offset 20), 4 consumed: size gcd(20, 4) = 4, page 7
    // starts at entry 24.
    assert_eq!(test_resume_after(page(10, 3), 4), Some((4, 7)));
    // Offset 30, 7 consumed: only size 1 lines up; page 38 starts at 37.
    assert_eq!(test_resume_after(page(10, 4), 7), Some((1, 38)));
    // Past the last page allowed, or nothing consumed: no resume.
    assert_eq!(test_resume_after(page(100, 2), 7), None);
    assert_eq!(test_resume_after(page(100, 1), 0), None);
}

// ----- arguments ------------------------------------------------------------------------

#[tokio::test]
async fn bad_ci_feedback_arguments_are_refused_before_any_request() {
    let script = Arc::new(Script::default());
    let rig = rig(&script).await;
    for (name, arguments) in [
        ("get_check_runs_for_ref", json!({})),
        ("get_check_runs_for_ref", json!({"ref": ""})),
        ("get_check_runs_for_ref", json!({"ref": ".."})),
        ("get_check_runs_for_ref", json!({"ref": "main\u{0000}"})),
        (
            "get_check_runs_for_ref",
            json!({"ref": "main", "status": "done"}),
        ),
        (
            "get_check_runs_for_ref",
            json!({"ref": "main", "max_count": 0}),
        ),
        (
            "get_check_runs_for_ref",
            json!({"ref": "main", "max_count": 101}),
        ),
        (
            "get_check_runs_for_ref",
            json!({"ref": "main", "page": 101}),
        ),
        ("get_check_runs_for_ref", json!({"ref": "main", "sha": "x"})),
        ("get_combined_status_for_ref", json!({"ref": "."})),
        (
            "get_combined_status_for_ref",
            json!({"ref": "main", "page": 101}),
        ),
        (
            "get_combined_status_for_ref",
            json!({"ref": "main", "sha": "x"}),
        ),
        ("list_pull_request_reviews", json!({})),
        ("list_pull_request_reviews", json!({"pr_number": 0})),
        ("list_pull_request_reviews", json!({"pr_number": "twelve"})),
        (
            "list_pull_request_review_comments",
            json!({"pr_number": 1, "page": 0}),
        ),
        (
            "list_pull_request_review_comments",
            json!({"pr_number": 1, "repo_name": "nope"}),
        ),
    ] {
        assert!(
            rig.try_call(name, arguments.clone()).await.is_err(),
            "{name} {arguments}"
        );
    }
    assert!(script.hits().is_empty(), "{:?}", script.hits());
}

// ----- a GitHub App credential ------------------------------------------------------------

/// The reads need only Checks, Commit statuses and Pull requests read: each
/// is one GET with the App's installation token, never the App JWT.
#[tokio::test]
async fn a_github_app_credential_reads_ci_feedback_with_an_installation_token() {
    let mut app = settings(&[]);
    app.insert(
        "github_configuration".to_owned(),
        json!({
            "configuration_type": "github",
            "base_url": "https://github.example.test/api/v3/",
            // Its own App id: installation tokens are cached per process
            // by App and repository, and the writes suite uses 7001.
            "app_id": "7101",
            "app_private_key": format!(
                "-----BEGIN PRIVATE KEY-----\n{}\n-----END PRIVATE KEY-----",
                super::github_tests::TEST_PKCS8_KEY_BODY
            ),
        }),
    );
    let script = Arc::new(Script::default());
    script.json("GET", "/installation", 200, json!({"id": 5}));
    script.json_at(
        "POST",
        "/app/installations/5/access_tokens",
        201,
        json!({"token": "ghs_fixture_installation", "expires_at": "2099-01-01T00:00:00Z"}),
    );
    script.json(
        "GET",
        "/commits/main/check-runs",
        200,
        json!({"total_count": 0, "check_runs": []}),
    );
    script.json(
        "GET",
        "/commits/main/status",
        200,
        json!({"state": "pending", "sha": SHA, "total_count": 0, "statuses": []}),
    );
    script.json("GET", "/pulls/12/reviews", 200, json!([]));
    script.json("GET", "/pulls/12/comments", 200, json!([]));
    let rig = rig_with_settings(script.clone(), None, &app).await;
    rig.call("get_check_runs_for_ref", json!({"ref": "main"}))
        .await;
    rig.call("get_combined_status_for_ref", json!({"ref": "main"}))
        .await;
    rig.call("list_pull_request_reviews", json!({"pr_number": 12}))
        .await;
    rig.call(
        "list_pull_request_review_comments",
        json!({"pr_number": 12}),
    )
    .await;
    let hits = script.hits();
    let lines: Vec<String> = hits
        .iter()
        .map(|hit| format!("{} {}", hit.method, hit.path))
        .collect();
    assert_eq!(
        lines,
        [
            "GET /api/v3/repos/EliteaAI/elitea-platform/installation",
            "POST /api/v3/app/installations/5/access_tokens",
            "GET /api/v3/repos/EliteaAI/elitea-platform/commits/main/check-runs",
            "GET /api/v3/repos/EliteaAI/elitea-platform/commits/main/status",
            "GET /api/v3/repos/EliteaAI/elitea-platform/pulls/12/reviews",
            "GET /api/v3/repos/EliteaAI/elitea-platform/pulls/12/comments",
        ]
    );
    for hit in &hits[2..] {
        assert_eq!(
            hit.authorization.as_deref(),
            Some("Bearer ghs_fixture_installation")
        );
    }
}

// ----- create_pull_request's draft flag (#3870) ---------------------------------------------

fn created_pull(script: &Script) {
    script.json(
        "POST",
        "/pulls",
        201,
        json!({"number": 7, "draft": true, "html_url": "https://github.example.test/EliteaAI/elitea-platform/pull/7"}),
    );
}

#[tokio::test]
async fn draft_true_opens_a_draft_and_the_answer_says_so() {
    let script = Arc::new(Script::default());
    created_pull(&script);
    let rig = rig(&script).await;
    let says = rig
        .says(
            "create_pull_request",
            json!({"title": "Add x", "body": "Why", "head": "work", "draft": true}),
        )
        .await;
    assert_eq!(
        says,
        "Pull request created successfully as a draft! PR #7, URL: https://github.example.test/EliteaAI/elitea-platform/pull/7"
    );
    let sent = body_of(&script.writes()[0]).clone();
    assert_eq!(sent["draft"], true);
    assert_eq!(sent["head"], "work");
    assert_eq!(sent["base"], "main");
}

#[tokio::test]
async fn without_the_setting_draft_false_or_absent_sends_no_draft_field() {
    for arguments in [
        json!({"title": "t", "body": "b", "head": "work"}),
        json!({"title": "t", "body": "b", "head": "work", "draft": false}),
        json!({"title": "t", "body": "b", "head": "work", "draft": null}),
    ] {
        let script = Arc::new(Script::default());
        created_pull(&script);
        let rig = rig(&script).await;
        let says = rig.says("create_pull_request", arguments.clone()).await;
        assert!(
            says.starts_with("Pull request created successfully! PR #7"),
            "{says}"
        );
        // The exact request a ready pull request always was.
        assert!(
            body_of(&script.writes()[0]).get("draft").is_none(),
            "{arguments}"
        );
    }
}

#[tokio::test]
async fn the_always_draft_setting_overrules_draft_false_and_says_so() {
    let script = Arc::new(Script::default());
    created_pull(&script);
    let rig = rig_with_settings(script.clone(), None, &always_draft_settings(json!(true))).await;
    let says = rig
        .says(
            "create_pull_request",
            json!({"title": "t", "body": "b", "head": "work", "draft": false}),
        )
        .await;
    assert_eq!(body_of(&script.writes()[0])["draft"], true);
    assert!(
        says.starts_with("Pull request created successfully as a draft! PR #7"),
        "{says}"
    );
    assert!(says.contains("always-draft setting is on"), "{says}");
    assert!(
        says.contains("draft=false was asked for and was not applied"),
        "{says}"
    );

    // Absent: still a draft, and the answer names the setting only.
    let says = rig
        .says(
            "create_pull_request",
            json!({"title": "t", "body": "b", "head": "work"}),
        )
        .await;
    assert_eq!(body_of(&script.writes()[1])["draft"], true);
    assert!(says.contains("always-draft setting is on"), "{says}");
    assert!(!says.contains("draft=false"), "{says}");
}

#[tokio::test]
async fn a_draft_that_is_not_a_boolean_is_refused_without_a_write() {
    let script = Arc::new(Script::default());
    let rig = rig(&script).await;
    let says = rig
        .says(
            "create_pull_request",
            json!({"title": "t", "body": "b", "head": "work", "draft": "yes"}),
        )
        .await;
    assert!(says.contains("`draft` must be true or false"), "{says}");
    assert!(script.writes().is_empty());
}

#[tokio::test]
async fn the_create_pull_request_schema_lists_an_optional_draft() {
    let script = Arc::new(Script::default());
    let rig = rig(&script).await;
    let schema = rig
        .tool("create_pull_request")
        .parameters_schema()
        .expect("schema");
    assert_eq!(
        schema["properties"]["draft"]["type"],
        json!(["boolean", "null"])
    );
    assert_eq!(schema["properties"]["draft"]["default"], false);
    assert_eq!(schema["required"], json!(["title", "body", "head"]));
    assert!(
        rig.tool("create_pull_request")
            .description()
            .contains("draft")
    );
}

/// The cloud executor's pull request through a bound toolkit honours the
/// toolkit's setting too: every pull request the toolkit opens is a draft.
#[tokio::test]
async fn the_always_draft_setting_holds_for_the_cloud_executor_pull_request() {
    let script = Arc::new(Script::default());
    created_pull(&script);
    let rig = rig_with_settings(script.clone(), None, &always_draft_settings(json!(true))).await;
    let opened = open_pull_request_from_branch(&rig.client, "t", "b", "elitea/work", "main")
        .await
        .expect("opened");
    assert_eq!(opened.0, 7);
    assert!(opened.2, "the answer knows the setting made it a draft");
    assert_eq!(body_of(&script.writes()[0])["draft"], true);

    let script = Arc::new(Script::default());
    created_pull(&script);
    let rig = self::rig(&script).await;
    let opened = open_pull_request_from_branch(&rig.client, "t", "b", "elitea/work", "main")
        .await
        .expect("opened");
    assert!(!opened.2);
    assert!(body_of(&script.writes()[0]).get("draft").is_none());
}

#[test]
fn the_always_draft_setting_defaults_off_and_fails_safe_to_on() {
    let parse = |value: Value| GitHubToolkitConfig::parse(&always_draft_settings(value));
    assert!(
        !GitHubToolkitConfig::parse(&settings(&[]))
            .expect("absent")
            .always_draft_pull_requests()
    );
    assert!(
        !parse(Value::Null)
            .expect("null")
            .always_draft_pull_requests()
    );
    assert!(
        !parse(json!(false))
            .expect("false")
            .always_draft_pull_requests()
    );
    assert!(
        parse(json!(true))
            .expect("true")
            .always_draft_pull_requests()
    );
    // A malformed stored value never invalidates the configuration
    // (indexing and Inventory read it too) and counts as on: drafts are the
    // safe side. elitea-main refuses such a value at save.
    for malformed in [
        json!("true"),
        json!("false"),
        json!(0),
        json!({}),
        json!([]),
    ] {
        let config = parse(malformed.clone())
            .unwrap_or_else(|_| panic!("{malformed} must not refuse the configuration"));
        assert!(config.always_draft_pull_requests(), "{malformed}");
    }
}

#[tokio::test]
async fn a_repository_without_drafts_names_the_setting_to_turn_off() {
    let refusal = json!({"message": "Validation Failed", "errors": [{"message": "Draft pull requests are not supported in this repository."}]});
    let script = Arc::new(Script::default());
    script.json("POST", "/pulls", 422, refusal.clone());
    let rig = rig_with_settings(script.clone(), None, &always_draft_settings(json!(true))).await;
    let says = rig
        .says(
            "create_pull_request",
            json!({"title": "t", "body": "b", "head": "work", "draft": false}),
        )
        .await;
    assert!(
        says.contains("Draft pull requests are not supported"),
        "{says}"
    );
    assert!(says.contains("turn the setting off"), "{says}");

    // Asked for by the call: the advice is to ask without a draft.
    let script = Arc::new(Script::default());
    script.json("POST", "/pulls", 422, refusal);
    let rig = self::rig(&script).await;
    let says = rig
        .says(
            "create_pull_request",
            json!({"title": "t", "body": "b", "head": "work", "draft": true}),
        )
        .await;
    assert!(says.contains("call again with draft=false"), "{says}");

    // Another refusal of a ready pull request is GitHub's reason alone.
    let script = Arc::new(Script::default());
    script.json(
        "POST",
        "/pulls",
        422,
        json!({"message": "Validation Failed", "errors": [{"message": "A pull request already exists for EliteaAI:work."}]}),
    );
    let rig = self::rig(&script).await;
    let says = rig
        .says(
            "create_pull_request",
            json!({"title": "t", "body": "b", "head": "work"}),
        )
        .await;
    assert!(!says.contains("draft"), "{says}");
}

#[tokio::test]
async fn the_combined_status_reads_the_page_asked_for() {
    let script = Arc::new(Script::default());
    script.json(
        "GET",
        "/commits/main/status",
        200,
        json!({"state": "pending", "sha": SHA, "total_count": 150, "statuses": [
            {"context": "c101", "state": "pending"}
        ]}),
    );
    let rig = rig(&script).await;
    let answer = rig
        .call(
            "get_combined_status_for_ref",
            json!({"ref": "main", "max_count": 100, "page": 2}),
        )
        .await;
    assert_eq!(answer["page"], 2);
    assert_eq!(answer["next_page"], Value::Null);
    assert_eq!(answer["count"], 1);
    assert_eq!(script.hits()[0].query, "per_page=100&page=2");
    let first = rig
        .call("get_combined_status_for_ref", json!({"ref": "main"}))
        .await;
    assert_eq!(first["next_page"], 2, "{first}");
}

// ----- milestones ------------------------------------------------------------------

const MILESTONES: &str = "https://github.example.test/EliteaAI/elitea-platform/milestone";

fn milestone(number: u64, title: &str, state: &str, due_on: &Value) -> Value {
    // Trimmed from a real `GET /milestones` answer.
    json!({
        "url": format!("https://github.example.test/api/v3/repos/EliteaAI/elitea-platform/milestones/{number}"),
        "html_url": format!("{MILESTONES}/{number}"),
        "id": 1_000 + number,
        "number": number,
        "title": title,
        "description": "never projected",
        "creator": {"login": "octocat"},
        "open_issues": 4,
        "closed_issues": 9,
        "state": state,
        "created_at": "2026-12-01T09:00:00Z",
        "updated_at": "2026-12-10T09:00:00Z",
        "due_on": due_on,
        "closed_at": null
    })
}

#[tokio::test]
async fn the_milestone_tools_are_classified_like_the_issue_tools() {
    let script = Arc::new(Script::default());
    let rig = rig(&script).await;
    // The read is declared `read`; the writes are undeclared, so `write`
    // exactly as create_issue and update_issue are.
    let list = rig.tool("list_milestones");
    assert!(list.is_read_only());
    assert!(list.is_concurrency_safe());
    assert_eq!(
        declared_category("github", "list_milestones"),
        Some(ToolCategory::Read)
    );
    assert_eq!(
        list.parameters_schema().expect("schema")["additionalProperties"],
        false
    );
    for name in [
        "create_milestone",
        "update_milestone",
        "create_issue",
        "update_issue",
    ] {
        let tool = rig.tool(name);
        assert!(!tool.is_read_only(), "{name}");
        assert!(!tool.is_concurrency_safe(), "{name}");
        // Declared `write` (ADR-0080 S5b): the category an undeclared tool
        // had, now stated.
        assert_eq!(
            declared_category("github", name),
            Some(ToolCategory::Write),
            "{name}"
        );
        assert_eq!(
            tool_category("github", None, name),
            ToolCategory::Write,
            "{name}"
        );
    }
    assert_eq!(MILESTONE_TOOLS.len(), 3);
    for name in MILESTONE_TOOLS {
        rig.tool(name);
    }
    assert!(script.hits().is_empty(), "building tools sends nothing");
}

#[tokio::test]
async fn list_milestones_answers_one_projected_page_of_the_open_ones_by_default() {
    let script = Arc::new(Script::default());
    script.json(
        "GET",
        "/milestones",
        200,
        json!([
            milestone(3, "Release 1.2", "open", &json!("2027-01-31T08:00:00Z")),
            milestone(4, "Someday", "open", &Value::Null)
        ]),
    );
    let rig = rig(&script).await;
    let answer = rig.call("list_milestones", json!({})).await;
    assert_eq!(
        answer,
        json!({
            "repository": "EliteaAI/elitea-platform",
            "state": "open",
            "page": 1,
            "count": 2,
            "next_page": null,
            "milestones": [
                {"number": 3, "title": "Release 1.2", "state": "open", "due_on": "2027-01-31T08:00:00+00:00",
                 "open_issues": 4, "closed_issues": 9, "url": format!("{MILESTONES}/3")},
                {"number": 4, "title": "Someday", "state": "open", "due_on": null,
                 "open_issues": 4, "closed_issues": 9, "url": format!("{MILESTONES}/4")}
            ]
        })
    );
    assert_eq!(
        script.hits()[0].query,
        "per_page=100&page=1&state=open&sort=due_on&direction=asc"
    );
    rig.call(
        "list_milestones",
        json!({"state": "all", "max_count": 2, "page": 2, "repo_name": "EliteaAI/elitea-platform"}),
    )
    .await;
    assert_eq!(
        script.hits()[1].query,
        "per_page=2&page=2&state=all&sort=due_on&direction=asc"
    );
    // A full page may have a next one.
    let full = rig.call("list_milestones", json!({"max_count": 2})).await;
    assert_eq!(full["next_page"], 2);
}

#[tokio::test]
async fn list_milestones_refuses_bad_arguments_before_any_request() {
    let script = Arc::new(Script::default());
    let rig = rig(&script).await;
    for arguments in [
        json!({"state": "merged"}),
        json!({"state": 1}),
        json!({"max_count": 101}),
        json!({"page": 0}),
        json!({"repo_name": "nope"}),
        json!({"sort": "due_on"}),
    ] {
        assert!(
            rig.try_call("list_milestones", arguments.clone())
                .await
                .is_err(),
            "{arguments}"
        );
    }
    assert!(script.hits().is_empty(), "{:?}", script.hits());
    // A missing repository is the tool's error, not a panic.
    let missing = Arc::new(Script::default());
    missing.json("GET", "/milestones", 404, json!({"message": "Not Found"}));
    let error = self::rig(&missing)
        .await
        .try_call("list_milestones", json!({}))
        .await
        .expect_err("a missing repository");
    assert!(error.to_string().contains("not found"), "{error}");
}

#[tokio::test]
async fn create_milestone_sends_a_normalised_due_date_and_answers_number_and_url() {
    let script = Arc::new(Script::default());
    script.json(
        "POST",
        "/milestones",
        201,
        json!({"number": 7, "html_url": format!("{MILESTONES}/7")}),
    );
    let rig = rig(&script).await;
    let says = rig
        .says("create_milestone", json!({"title": "Release 1.3"}))
        .await;
    assert_eq!(
        says,
        format!("Milestone created successfully! Number: 7, URL: {MILESTONES}/7")
    );
    assert_eq!(
        body_of(&script.writes()[0]),
        &json!({"title": "Release 1.3"})
    );
    rig.says(
        "create_milestone",
        json!({"title": "Release 1.3", "description": "## Goal", "due_on": "2027-01-31"}),
    )
    .await;
    assert_eq!(
        body_of(&script.writes()[1]),
        &json!({"title": "Release 1.3", "description": "## Goal\n\nGenerated with Elitea AI", "due_on": "2027-01-31T12:00:00Z"})
    );
    rig.says(
        "create_milestone",
        json!({"title": "Release 1.3", "due_on": "2027-01-31T12:30:00+02:00"}),
    )
    .await;
    assert_eq!(
        body_of(&script.writes()[2]),
        &json!({"title": "Release 1.3", "due_on": "2027-01-31T10:30:00Z"})
    );
}

#[tokio::test]
async fn a_bad_milestone_call_is_told_what_is_wrong_and_sends_nothing() {
    let script = Arc::new(Script::default());
    let rig = rig(&script).await;
    let says = rig
        .says(
            "create_milestone",
            json!({"title": "x", "due_on": "next friday"}),
        )
        .await;
    assert!(says.contains("`due_on` must be a date"), "{says}");
    let says = rig.says("create_milestone", json!({"title": "  "})).await;
    assert_eq!(says, "`title` is required and must not be empty");
    let says = rig
        .says("update_milestone", json!({"milestone_number": 3}))
        .await;
    assert!(says.starts_with("Nothing to update"), "{says}");
    let says = rig
        .says(
            "update_milestone",
            json!({"milestone_number": 3, "state": "done"}),
        )
        .await;
    assert_eq!(says, "`state` must be 'open' or 'closed'");
    let says = rig
        .says(
            "update_milestone",
            json!({"milestone_number": 3, "due_on": "2027-13-45"}),
        )
        .await;
    assert!(says.contains("`due_on` must be a date"), "{says}");
    let says = rig
        .says(
            "update_milestone",
            json!({"milestone_number": 0, "title": "x"}),
        )
        .await;
    assert_eq!(says, "Milestone number is required.");
    assert!(script.hits().is_empty(), "{:?}", script.hits());
}

#[tokio::test]
async fn update_milestone_sends_only_what_it_is_given_and_a_blank_due_date_clears_it() {
    let script = Arc::new(Script::default());
    script.json(
        "PATCH",
        "/milestones/3",
        200,
        json!({"number": 3, "html_url": format!("{MILESTONES}/3")}),
    );
    let rig = rig(&script).await;
    let says = rig
        .says(
            "update_milestone",
            json!({"milestone_number": 3, "state": "closed"}),
        )
        .await;
    assert_eq!(
        says,
        format!("Milestone updated successfully! Updated details: Number: 3, URL: {MILESTONES}/3")
    );
    assert_eq!(body_of(&script.writes()[0]), &json!({"state": "closed"}));
    rig.says(
        "update_milestone",
        json!({"milestone_number": "3", "title": "T", "description": "", "due_on": "2027-02-01"}),
    )
    .await;
    assert_eq!(
        body_of(&script.writes()[1]),
        &json!({"title": "T", "description": "", "due_on": "2027-02-01T12:00:00Z"})
    );
    // A blank string clears it too, instead of being dropped.
    rig.says(
        "update_milestone",
        json!({"milestone_number": 3, "due_on": ""}),
    )
    .await;
    assert_eq!(body_of(&script.writes()[2]), &json!({"due_on": null}));

    let missing = Arc::new(Script::default());
    missing.json(
        "PATCH",
        "/milestones/99",
        404,
        json!({"message": "Not Found"}),
    );
    let says = self::rig(&missing)
        .await
        .says(
            "update_milestone",
            json!({"milestone_number": 99, "title": "x"}),
        )
        .await;
    assert!(says.contains("(404)"), "{says}");
}

#[tokio::test]
async fn create_issue_puts_a_new_issue_in_a_milestone_only_when_given_one() {
    let script = Arc::new(Script::default());
    script.json(
        "POST",
        "/issues",
        201,
        json!({"number": 12, "html_url": "https://github.example.test/EliteaAI/elitea-platform/issues/12"}),
    );
    let rig = rig(&script).await;
    rig.says("create_issue", json!({"title": "Bug"})).await;
    assert_eq!(
        body_of(&script.writes()[0]),
        &json!({"title": "Bug", "labels": [], "assignees": []})
    );
    rig.says("create_issue", json!({"title": "Bug", "milestone": 3}))
        .await;
    assert_eq!(
        body_of(&script.writes()[1]),
        &json!({"title": "Bug", "labels": [], "assignees": [], "milestone": 3})
    );
    // `null` on a new issue is the same as absent.
    rig.says("create_issue", json!({"title": "Bug", "milestone": null}))
        .await;
    assert_eq!(
        body_of(&script.writes()[2]),
        &json!({"title": "Bug", "labels": [], "assignees": []})
    );
    for bad in [json!(0), json!(-1), json!("three"), json!(true), json!(2.5)] {
        let says = rig
            .says(
                "create_issue",
                json!({"title": "Bug", "milestone": bad.clone()}),
            )
            .await;
        assert_eq!(
            says, "`milestone` must be a milestone number (1 or more)",
            "{bad}"
        );
    }
    assert_eq!(script.writes().len(), 3, "a bad milestone sends nothing");
}

#[tokio::test]
async fn update_issue_sets_keeps_or_clears_the_milestone() {
    let script = Arc::new(Script::default());
    script.json(
        "PATCH",
        "/issues/5",
        200,
        json!({"number": 5, "html_url": "https://github.example.test/EliteaAI/elitea-platform/issues/5"}),
    );
    let rig = rig(&script).await;
    // Absent keeps it: the request does not name the milestone.
    rig.says("update_issue", json!({"issue_id": 5, "state": "closed"}))
        .await;
    assert_eq!(body_of(&script.writes()[0]), &json!({"state": "closed"}));
    // A number sets it, also as the only change.
    rig.says("update_issue", json!({"issue_id": 5, "milestone": 3}))
        .await;
    assert_eq!(body_of(&script.writes()[1]), &json!({"milestone": 3}));
    // 0 clears it, and the answer says so.
    let says = rig
        .says("update_issue", json!({"issue_id": 5, "milestone": 0}))
        .await;
    assert_eq!(body_of(&script.writes()[2]), &json!({"milestone": null}));
    assert!(
        says.ends_with("The issue was removed from its milestone."),
        "{says}"
    );
    let says = rig
        .says("update_issue", json!({"issue_id": 5, "milestone": -1}))
        .await;
    assert_eq!(says, "`milestone` must be a milestone number (1 or more)");
    let says = rig.says("update_issue", json!({"issue_id": 5})).await;
    assert!(says.contains("labels, assignees or milestone"), "{says}");
    assert_eq!(script.writes().len(), 3);
}

// ----- the ref of a file read in another repository -------------------------------------

/// A file answer for `GET /contents/{path}`.
fn contents_of(text: &str) -> Value {
    use base64::Engine as _;
    json!({
        "type": "file",
        "encoding": "base64",
        "size": text.len(),
        "sha": SHA,
        "content": base64::engine::general_purpose::STANDARD.encode(text),
    })
}

/// The active branch belongs to the configured repository. A read in another
/// repository names no `ref` unless the call gives a branch, so GitHub uses
/// that repository's default branch; a read in the configured repository
/// still uses the active branch.
#[tokio::test]
async fn a_file_read_in_another_repository_does_not_use_the_active_branch() {
    for (arguments, other, query) in [
        (
            json!({"file_path": "notes.txt", "pattern": "beta", "repo_name": "EliteaAI/other"}),
            true,
            "",
        ),
        (
            json!({"file_path": "notes.txt", "pattern": "beta", "repo_name": "EliteaAI/other",
                   "branch": "release/v2"}),
            true,
            "ref=release%2Fv2",
        ),
        (
            json!({"file_path": "notes.txt", "pattern": "beta"}),
            false,
            "ref=feature%2Fruntime",
        ),
    ] {
        let script = Arc::new(Script::default());
        if other {
            script.json_at(
                "GET",
                "/repos/EliteaAI/other/contents/notes.txt",
                200,
                contents_of("alpha\nbeta\n"),
            );
        } else {
            script.json(
                "GET",
                "/contents/notes.txt",
                200,
                contents_of("alpha\nbeta\n"),
            );
        }
        let rig = rig(&script).await;
        rig.try_call("grep_file", arguments.clone())
            .await
            .unwrap_or_else(|error| panic!("{arguments}: {error}"));
        let hits = script.hits();
        assert_eq!(hits.len(), 1, "{arguments}");
        let expected = if other {
            "/api/v3/repos/EliteaAI/other/contents/notes.txt"
        } else {
            "/api/v3/repos/EliteaAI/elitea-platform/contents/notes.txt"
        };
        assert_eq!(hits[0].path, expected, "{arguments}");
        assert_eq!(hits[0].query, query, "{arguments}");
    }
}
