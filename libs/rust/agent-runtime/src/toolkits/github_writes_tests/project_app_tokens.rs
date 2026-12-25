//! Project-board writes under a GitHub App (#4098): the board's own GraphQL
//! calls carry a token for the board's repository and the issue's calls one
//! for the issue's repository, never just the toolkit's own repository's.

use std::collections::BTreeMap;
use std::sync::Arc;

use adk_core::{ReadonlyContext, ToolContext};
use serde_json::{Value, json};

use super::super::families::github::client::{GitHubApi, GitHubClient};
use super::super::families::github::config::GitHubToolkitConfig;
use super::super::families::github::tools::{WriteBinding, test_build_with_writer};
use super::super::policy::ToolAdmissionPolicy;
use super::{Rig, Script, body_of, context, create_script, issue_data, settings};

const BOARD: &str = "Bearer ghs_board";
const ISSUES: &str = "Bearer ghs_issues";

/// The toolkit authenticating as a GitHub App (its own app id: the token
/// cache is process-wide). Its own repository is `EliteaAI/elitea-platform`.
async fn app_rig(script: &Arc<Script>, app_id: &str) -> Rig {
    let mut app = settings(&[]);
    app.insert(
        "github_configuration".to_owned(),
        json!({
            "configuration_type": "github",
            "base_url": "https://github.example.test/api/v3/",
            "app_id": app_id,
            "app_private_key": format!(
                "-----BEGIN PRIVATE KEY-----\n{}\n-----END PRIVATE KEY-----",
                super::super::github_tests::TEST_PKCS8_KEY_BODY
            ),
        }),
    );
    let config = GitHubToolkitConfig::parse(&app).expect("an App configuration");
    let client =
        Arc::new(GitHubClient::test_with_transport(config, script.clone()).expect("client"));
    let api: Arc<dyn GitHubApi> = client.clone();
    let writer = WriteBinding {
        client: client.clone(),
        office: None,
    };
    let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
    let toolset = test_build_with_writer(
        "team-github",
        "EliteaAI/elitea-platform",
        &super::super::families::github::tools::test_served_names(),
        &policy,
        &api,
        &writer,
    )
    .expect("toolset");
    let readonly: Arc<dyn ReadonlyContext> = context();
    let tools = adk_core::Toolset::tools(&toolset, readonly)
        .await
        .expect("tools");
    Rig { tools, client }
}

/// The App is installed on `repository` (installation `installation`, on
/// selected repositories: the only kind another repository is used from),
/// which mints `token`.
fn install(script: &Script, repository: &str, installation: u64, token: &str) {
    script.json_at(
        "GET",
        &format!("/repos/{repository}/installation"),
        200,
        json!({"id": installation, "repository_selection": "selected"}),
    );
    script.json_at(
        "POST",
        &format!("/app/installations/{installation}/access_tokens"),
        201,
        json!({"token": token, "expires_at": "2099-01-01T00:00:00Z"}),
    );
}

fn issue_repository_data() -> Value {
    json!({"repository": {
        "id": "R2",
        "labels": {"nodes": [{"id": "L9", "name": "bug"}]},
        "assignableUsers": {"nodes": []}
    }})
}

/// Each GraphQL operation sent, with the `Authorization` it carried.
fn authorizations(script: &Script) -> Vec<(String, String)> {
    script
        .hits()
        .into_iter()
        .filter(|hit| hit.path == "/api/graphql")
        .map(|hit| {
            let body = hit.body.as_ref().expect("a GraphQL body");
            let query = body["query"].as_str().expect("query");
            let name = query
                .split_whitespace()
                .nth(1)
                .map(|word| word.split('(').next().unwrap_or(word).to_owned())
                .expect("an operation name");
            (name, hit.authorization.clone().expect("an authorization"))
        })
        .collect()
}

/// The repositories the App's installation tokens were narrowed to, in the
/// order they were minted.
fn minted_for(script: &Script) -> Vec<Value> {
    script
        .hits()
        .iter()
        .filter(|hit| hit.method == "POST" && hit.path.ends_with("/access_tokens"))
        .map(|hit| body_of(hit).clone())
        .collect()
}

fn asked_about_the_toolkits_repository(script: &Script) -> bool {
    script
        .hits()
        .iter()
        .any(|hit| hit.path.contains("elitea-platform"))
}

/// Every write after the first `fixed` operations: a project field goes
/// with the board's token, an issue's labels with the issue repository's.
fn assert_field_writes(sent: &[(String, String)], fixed: usize) {
    assert!(sent.len() > fixed, "{sent:?}");
    for (name, token) in &sent[fixed..] {
        let expected = match name.as_str() {
            "EliteaSetField" | "EliteaClearField" => BOARD,
            "EliteaAddLabels" | "EliteaRemoveLabels" => ISSUES,
            other => panic!("unexpected operation {other}"),
        };
        assert_eq!(token, expected, "{name}");
    }
}

fn pairs(sent: &[(String, String)]) -> Vec<(&str, &str)> {
    sent.iter()
        .map(|(name, token)| (name.as_str(), token.as_str()))
        .collect()
}

#[tokio::test]
async fn an_issue_on_a_board_in_another_repository_is_created_with_the_tokens_of_the_two_repositories()
 {
    let script = create_script();
    script.data("EliteaIssueRepo", issue_repository_data());
    install(&script, "EliteaAI/board", 5, "ghs_board");
    install(&script, "EliteaAI/issues", 6, "ghs_issues");
    let rig = app_rig(&script, "7201").await;
    let says = rig
        .says(
            "create_issue_on_project",
            json!({
                "board_repo": "EliteaAI/board", "issue_repo": "EliteaAI/issues",
                "project_title": "WebApp Redesign", "title": "t", "body": "b",
                "fields": {"Status": "Todo", "Labels": ["bug"]}
            }),
        )
        .await;
    assert!(
        says.starts_with("The issue with number '42' has been created."),
        "{says}"
    );
    let sent = authorizations(&script);
    assert_eq!(
        pairs(&sent[..4]),
        [
            ("EliteaBoard", BOARD),
            ("EliteaIssueRepo", ISSUES),
            ("EliteaDraft", BOARD),
            ("EliteaConvert", ISSUES),
        ]
    );
    assert_field_writes(&sent, 4);
    assert_eq!(
        minted_for(&script),
        [
            json!({"repositories": ["board"]}),
            json!({"repositories": ["issues"]})
        ]
    );
    assert!(!asked_about_the_toolkits_repository(&script));
}

#[tokio::test]
async fn an_issue_on_a_board_in_another_repository_is_updated_with_the_tokens_of_the_two_repositories()
 {
    let script = create_script();
    script.data("EliteaIssueRepo", issue_repository_data());
    script.data(
        "EliteaBoardIssue(",
        issue_data("ISSUE", 7, &[("ITEM", "PROJ")]),
    );
    script.data(
        "EliteaUpdateIssue",
        json!({"updateIssue": {"issue": {"id": "ISSUE", "number": 7}}}),
    );
    install(&script, "EliteaAI/board", 5, "ghs_board");
    install(&script, "EliteaAI/issues", 6, "ghs_issues");
    let rig = app_rig(&script, "7202").await;
    let says = rig
        .says(
            "update_issue_on_project",
            json!({
                "board_repo": "EliteaAI/board", "issue_repo": "EliteaAI/issues",
                "issue_number": "7", "project_title": "WebApp Redesign",
                "title": "t", "body": "b",
                "fields": {"Status": "Done", "Labels": []}
            }),
        )
        .await;
    assert!(
        says.starts_with("The issue with number '7' has been updated."),
        "{says}"
    );
    let sent = authorizations(&script);
    assert_eq!(
        pairs(&sent[..4]),
        [
            ("EliteaBoard", BOARD),
            ("EliteaIssueRepo", ISSUES),
            ("EliteaBoardIssue", ISSUES),
            ("EliteaUpdateIssue", ISSUES),
        ]
    );
    assert_field_writes(&sent, 4);
    assert!(!asked_about_the_toolkits_repository(&script));
}

#[tokio::test]
async fn an_issue_in_the_boards_repository_needs_the_app_there_and_not_on_the_toolkits_repository()
{
    let script = create_script();
    // The App covers the board's repository and not the toolkit's own.
    install(&script, "EliteaAI/board", 5, "ghs_board");
    let rig = app_rig(&script, "7203").await;
    let says = rig
        .says(
            "create_issue_on_project",
            json!({
                "board_repo": "EliteaAI/board", "project_title": "WebApp Redesign",
                "title": "t", "body": "b", "fields": {"Status": "Todo"}
            }),
        )
        .await;
    assert!(
        says.starts_with("The issue with number '42' has been created."),
        "{says}"
    );
    let sent = authorizations(&script);
    assert_eq!(
        sent.first().map(|(name, _)| name.as_str()),
        Some("EliteaBoard")
    );
    for (name, token) in &sent {
        assert_eq!(token, BOARD, "{name}");
    }
    assert_eq!(minted_for(&script), [json!({"repositories": ["board"]})]);
    assert!(!asked_about_the_toolkits_repository(&script));
}

/// The error text of a call that failed.
async fn failure(rig: &Rig, name: &str, arguments: Value) -> String {
    let tool = rig
        .tools
        .iter()
        .find(|tool| tool.name() == name)
        .unwrap_or_else(|| panic!("no tool {name}"));
    let context: Arc<dyn ToolContext> = context();
    match tool.execute(context, arguments).await {
        Ok(value) => panic!("{name} did not fail: {value}"),
        Err(error) => format!("{} {error}", error.code),
    }
}

#[tokio::test]
async fn an_issue_repository_the_app_is_not_installed_on_is_refused_before_anything_is_written() {
    let script = create_script();
    script.data("EliteaIssueRepo", issue_repository_data());
    install(&script, "EliteaAI/board", 5, "ghs_board");
    script.json_at(
        "GET",
        "/repos/EliteaAI/issues/installation",
        404,
        json!({"message": "Not Found"}),
    );
    let rig = app_rig(&script, "7204").await;
    let says = failure(
        &rig,
        "create_issue_on_project",
        json!({
            "board_repo": "EliteaAI/board", "issue_repo": "EliteaAI/issues",
            "project_title": "WebApp Redesign", "title": "t", "body": "b"
        }),
    )
    .await;
    assert!(says.starts_with("github.app.not_installed "), "{says}");
    // Only the board was read: no draft, and so nothing left on the board.
    let sent = authorizations(&script);
    assert_eq!(pairs(&sent), [("EliteaBoard", BOARD)]);
}
