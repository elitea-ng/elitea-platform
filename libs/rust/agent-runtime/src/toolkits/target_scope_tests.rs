use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};

use adk_core::{ReadonlyContext, Tool, ToolContext, Toolset};
use adk_tool::{FunctionTool, SimpleToolContext};
use async_trait::async_trait;
use serde_json::{Map, Value, json};

use super::{
    CallTargets, SETTING_KEY, TARGET_NOT_ALLOWED, TARGET_REQUIRED, TargetScope, allows, covers,
    default_target, guard_toolset, list_tool_name, parse_list, required_error,
};

fn object(value: &Value) -> Map<String, Value> {
    value.as_object().cloned().expect("an object")
}

fn contract() -> Value {
    serde_json::from_str(include_str!(
        "../../../../proto/contracts/toolkit-target-cases-v1.json"
    ))
    .expect("the contract is JSON")
}

/// The cases Main runs too (`toolkittargets/toolkittargets_test.go`).
#[test]
fn the_list_cases_match_the_shared_contract() {
    let contract = contract();
    let cases = contract["list_cases"].as_array().expect("list cases");
    assert!(cases.len() >= 20, "{} list cases", cases.len());
    for case in cases {
        let name = case["name"].as_str().expect("name");
        let tool_type = case["type"].as_str().expect("type");
        let mut settings = Map::new();
        if case["absent"] != json!(true) {
            settings.insert(SETTING_KEY.to_owned(), case["value"].clone());
        }
        let parsed = parse_list(tool_type, &settings);
        if case["valid"] == json!(true) {
            let want: Vec<String> = case["canonical"]
                .as_array()
                .expect("canonical")
                .iter()
                .map(|entry| entry.as_str().expect("entry").to_owned())
                .collect();
            assert_eq!(parsed, Ok(want), "{name}");
        } else {
            assert!(parsed.is_err(), "{name} was accepted");
        }
    }
}

#[test]
fn the_covers_cases_match_the_shared_contract() {
    let contract = contract();
    let cases = contract["covers_cases"].as_array().expect("covers cases");
    assert!(cases.len() >= 8);
    for case in cases {
        let entry = case["entry"].as_str().expect("entry");
        let target = case["target"].as_str().expect("target");
        assert_eq!(
            covers(entry, target),
            case["covers"] == json!(true),
            "{entry} / {target}"
        );
    }
}

#[test]
fn the_default_cases_match_the_shared_contract() {
    let contract = contract();
    let cases = contract["default_cases"].as_array().expect("default cases");
    assert!(cases.len() >= 8);
    for case in cases {
        let name = case["name"].as_str().expect("name");
        let tool_type = case["type"].as_str().expect("type");
        let got = default_target(tool_type, &object(&case["settings"]));
        assert_eq!(got.as_deref(), case["default"].as_str(), "{name}");
    }
}

#[test]
fn the_setting_key_is_the_one_the_catalogue_offers() {
    assert_eq!(SETTING_KEY, "allowed_targets");
    for tool_type in [
        "github",
        "bitbucket",
        "ado_repos",
        "ado_boards",
        "ado_plans",
        "ado_wiki",
        "qtest",
    ] {
        let scope = TargetScope::from_settings(tool_type, &Map::new()).expect("no list");
        assert!(scope.is_some(), "{tool_type}");
    }
    assert!(
        TargetScope::from_settings("jira", &Map::new())
            .expect("no list")
            .is_none()
    );
}

#[test]
fn an_empty_list_allows_every_target() {
    assert!(allows(&[], "any/thing"));
    assert!(!allows(&["acme/widgets".to_owned()], "acme/other"));
    assert!(allows(&["acme/*".to_owned()], "ACME/Other"));
}

/// One family's call, as the resolver reads it.
struct Family {
    tool_type: &'static str,
    /// The settings of a toolkit with a default and no list.
    settings: Value,
    /// The settings of a toolkit with no default.
    no_default: Value,
    /// The tool and arguments of a call that names a target of its own.
    tool: &'static str,
    named: Value,
    /// What that call resolves to.
    resolved: &'static str,
    /// What a call that names none resolves to.
    default: &'static str,
}

fn families() -> Vec<Family> {
    vec![
        Family {
            tool_type: "github",
            settings: json!({"repository": "acme/widgets"}),
            no_default: json!({}),
            tool: "list_branches_in_repo",
            named: json!({"repo_name": "other/tool"}),
            resolved: "other/tool",
            default: "acme/widgets",
        },
        Family {
            tool_type: "bitbucket",
            settings: json!({"project": "PRJ", "repository": "app"}),
            no_default: json!({}),
            tool: "list_branches",
            named: json!({"project": "PRJ", "repository": "lib"}),
            resolved: "PRJ/lib",
            default: "PRJ/app",
        },
        Family {
            tool_type: "ado_repos",
            settings: json!({"project": "Proj", "repository_id": "Repo"}),
            no_default: json!({}),
            tool: "list_branches_in_repo",
            named: json!({"project": "Other", "repository_id": "lib"}),
            resolved: "Other/lib",
            default: "Proj/Repo",
        },
        Family {
            tool_type: "ado_boards",
            settings: json!({"project": "Proj"}),
            no_default: json!({}),
            tool: "search_work_items",
            named: json!({"project": "Other"}),
            resolved: "Other",
            default: "Proj",
        },
        Family {
            tool_type: "qtest",
            settings: json!({"qtest_project_id": 7}),
            no_default: json!({}),
            tool: "find_test_cases_by_requirement_id",
            named: json!({"project_id": 9}),
            resolved: "9",
            default: "7",
        },
    ]
}

fn scope(tool_type: &str, settings: &Value, list: Option<Value>) -> TargetScope {
    let mut settings = object(settings);
    if let Some(list) = list {
        settings.insert(SETTING_KEY.to_owned(), list);
    }
    TargetScope::from_settings(tool_type, &settings)
        .expect("a readable list")
        .expect("a family with targets")
}

fn no_arguments() -> Map<String, Value> {
    Map::new()
}

/// The shared path: the same resolver serves all four families.
#[test]
fn a_toolkit_with_no_list_resolves_the_argument_else_the_default_for_every_family() {
    for family in families() {
        let scope = scope(family.tool_type, &family.settings, None);
        assert!(!scope.is_restricted(), "{}", family.tool_type);
        assert_eq!(
            scope
                .resolve(family.tool, &object(&family.named))
                .expect("a named target runs")
                .as_deref(),
            Some(family.resolved),
            "{}",
            family.tool_type
        );
        assert_eq!(
            scope
                .resolve(family.tool, &no_arguments())
                .expect("the default runs")
                .as_deref(),
            Some(family.default),
            "{}",
            family.tool_type
        );
    }
}

#[test]
fn a_toolkit_with_no_default_and_no_list_runs_a_named_call_and_refuses_an_unnamed_one() {
    for family in families() {
        let scope = scope(family.tool_type, &family.no_default, None);
        // Only the families whose tools take a target can name one.
        if family.named != json!({}) {
            let named = match family.tool_type {
                // A Bitbucket call names both halves, or the toolkit cannot
                // complete the target.
                "bitbucket" => json!({"project": "PRJ", "repository": "lib"}),
                _ => family.named.clone(),
            };
            assert_eq!(
                scope
                    .resolve(family.tool, &object(&named))
                    .expect("a named target runs")
                    .as_deref(),
                Some(family.resolved),
                "{}",
                family.tool_type
            );
        }
        let refusal = scope
            .resolve(family.tool, &no_arguments())
            .expect_err("a call that names none has no target");
        assert_eq!(refusal.code(), TARGET_REQUIRED, "{}", family.tool_type);
        assert!(
            refusal.message().contains("Allowed targets: any"),
            "{}: {}",
            family.tool_type,
            refusal.message()
        );
    }
}

#[test]
fn a_one_repository_list_refuses_another_and_names_the_list_and_the_default() {
    let github = scope(
        "github",
        &json!({"repository": "acme/widgets"}),
        Some(json!(["acme/widgets"])),
    );
    let refusal = github
        .resolve(
            "list_branches_in_repo",
            &object(&json!({"repo_name": "acme/other"})),
        )
        .expect_err("another repository");
    assert_eq!(refusal.code(), TARGET_NOT_ALLOWED);
    for part in [
        "acme/other",
        "Allowed targets: acme/widgets",
        "default repository is acme/widgets",
    ] {
        assert!(
            refusal.message().contains(part),
            "{part}: {}",
            refusal.message()
        );
    }
    // The default, and the same repository in another case, run.
    assert!(github.resolve("get_issues", &no_arguments()).is_ok());
    assert!(
        github
            .resolve(
                "get_issues",
                &object(&json!({"repo_name": " ACME/Widgets "}))
            )
            .is_ok()
    );
}

#[test]
fn a_pattern_allows_the_repositories_of_an_owner_and_no_other() {
    let github = scope(
        "github",
        &json!({"repository": "acme/widgets"}),
        Some(json!(["acme/*"])),
    );
    assert!(
        github
            .resolve("read_file", &object(&json!({"repo_name": "acme/anything"})))
            .is_ok()
    );
    for other in ["acmecorp/widgets", "other/acme", "acme/a/b", "acme/*/x"] {
        let refusal = github
            .resolve("read_file", &object(&json!({"repo_name": other})))
            .expect_err(other);
        assert_eq!(refusal.code(), TARGET_NOT_ALLOWED, "{other}");
    }
}

#[test]
fn the_github_tools_that_name_the_repository_another_way_are_judged_by_that_name() {
    let github = scope(
        "github",
        &json!({"repository": "acme/widgets"}),
        Some(json!(["acme/widgets"])),
    );
    for (tool, key) in [
        ("list_project_issues", "board_repo"),
        ("search_project_issues", "board_repo"),
        ("wait_for_ci", "repository"),
    ] {
        let named = |target: &str| {
            let mut arguments = Map::new();
            arguments.insert(key.to_owned(), json!(target));
            arguments
        };
        let refusal = github.resolve(tool, &named("other/tool")).expect_err(tool);
        assert_eq!(refusal.code(), TARGET_NOT_ALLOWED, "{tool}");
        assert!(
            github.resolve(tool, &named("acme/widgets")).is_ok(),
            "{tool}"
        );
    }
    // `get_me` reads the account, not a repository.
    assert_eq!(
        github
            .resolve("get_me", &no_arguments())
            .expect("get_me runs"),
        None
    );
}

#[test]
fn a_value_that_is_not_a_target_is_refused_only_when_there_is_a_list() {
    let open = scope("github", &json!({"repository": "acme/widgets"}), None);
    let listed = scope(
        "github",
        &json!({"repository": "acme/widgets"}),
        Some(json!(["acme/widgets"])),
    );
    let arguments = object(&json!({"repo_name": 5}));
    // Without a list the tool judges the value, as it always did.
    assert_eq!(
        open.resolve("read_file", &arguments).expect("no list"),
        None
    );
    let refusal = listed.resolve("read_file", &arguments).expect_err("a list");
    assert_eq!(refusal.code(), TARGET_NOT_ALLOWED);
}

#[test]
fn a_default_outside_the_list_refuses_a_call_that_names_none() {
    for (tool_type, settings, list) in [
        (
            "github",
            json!({"repository": "acme/widgets"}),
            json!(["other/*"]),
        ),
        (
            "ado_repos",
            json!({"project": "Proj", "repository_id": "Repo"}),
            json!(["Other"]),
        ),
        ("ado_wiki", json!({"project": "Proj"}), json!(["Other"])),
        ("qtest", json!({"qtest_project_id": 7}), json!([8])),
    ] {
        let scope = scope(tool_type, &settings, Some(list));
        let refusal = scope
            .resolve("any_tool", &no_arguments())
            .expect_err(tool_type);
        assert_eq!(refusal.code(), TARGET_NOT_ALLOWED, "{tool_type}");
    }
    // A project entry covers the repositories of the project.
    let covered = scope(
        "ado_repos",
        &json!({"project": "Proj", "repository_id": "Repo"}),
        Some(json!(["Proj"])),
    );
    assert!(covered.resolve("any_tool", &no_arguments()).is_ok());
}

#[test]
fn a_bitbucket_call_may_name_one_half_and_take_the_other_from_the_toolkit() {
    let bitbucket = scope(
        "bitbucket",
        &json!({"project": "PRJ", "repository": "app"}),
        Some(json!(["PRJ/*"])),
    );
    let by_repository = bitbucket
        .resolve("list_branches", &object(&json!({"repository": "lib"})))
        .expect("PRJ/lib is on the list");
    assert_eq!(by_repository.as_deref(), Some("PRJ/lib"));
    let refusal = bitbucket
        .resolve("list_branches", &object(&json!({"project": "OTHER"})))
        .expect_err("OTHER/app is not");
    assert_eq!(refusal.code(), TARGET_NOT_ALLOWED);
    // The values a model sends for "nothing" are no target.
    assert_eq!(
        bitbucket
            .resolve(
                "list_branches",
                &object(&json!({"project": "none", "repository": "N/A"}))
            )
            .expect("the default")
            .as_deref(),
        Some("PRJ/app")
    );
}

#[test]
fn a_bitbucket_toolkit_with_only_a_project_asks_for_the_repository_in_the_sdk_sentence() {
    let bitbucket = scope("bitbucket", &json!({"project": "PRJ"}), None);
    let refusal = bitbucket
        .resolve("list_branches", &no_arguments())
        .expect_err("no repository");
    assert_eq!(refusal.code(), TARGET_REQUIRED);
    assert!(
        refusal
            .message()
            .starts_with("No repository specified: pass project="),
        "{}",
        refusal.message()
    );
    // The call completes the target with the toolkit's own project.
    assert_eq!(
        bitbucket
            .resolve("list_branches", &object(&json!({"repository": "lib"})))
            .expect("PRJ/lib")
            .as_deref(),
        Some("PRJ/lib")
    );
}

#[test]
fn a_qtest_project_is_read_as_the_tool_reads_it() {
    let qtest = scope("qtest", &json!({"qtest_project_id": 7}), Some(json!([7])));
    for allowed in [json!(7), json!("7"), json!(" '7' ")] {
        assert!(
            qtest
                .resolve(
                    "find_test_cases_by_requirement_id",
                    &object(&json!({"project_id": allowed.clone()}))
                )
                .is_ok(),
            "{allowed}"
        );
    }
    for refused in [json!(8), json!("8"), json!("seven"), json!(0), json!([7])] {
        let refusal = qtest
            .resolve(
                "find_test_cases_by_requirement_id",
                &object(&json!({"project_id": refused.clone()})),
            )
            .expect_err(&refused.to_string());
        assert_eq!(refusal.code(), TARGET_NOT_ALLOWED, "{refused}");
    }
}

#[test]
fn a_list_the_family_cannot_read_builds_no_scope() {
    for (tool_type, list) in [
        ("github", json!("acme/widgets")),
        ("github", json!(["acme"])),
        ("qtest", json!(["seven"])),
        ("ado_boards", json!(["a/b"])),
    ] {
        let mut settings = Map::new();
        settings.insert(SETTING_KEY.to_owned(), list);
        assert!(
            TargetScope::from_settings(tool_type, &settings).is_err(),
            "{tool_type}"
        );
    }
    assert!(
        TargetScope::from_settings("jira", &object(&json!({"allowed_targets": "x"})))
            .expect("a type with no list")
            .is_none()
    );
}

struct Fixed(Vec<Arc<dyn Tool>>);

#[async_trait]
impl Toolset for Fixed {
    fn name(&self) -> &'static str {
        "fixture"
    }

    async fn tools(&self, _ctx: Arc<dyn ReadonlyContext>) -> adk_core::Result<Vec<Arc<dyn Tool>>> {
        Ok(self.0.clone())
    }
}

fn counted(name: &str, runs: &Arc<AtomicUsize>) -> Arc<dyn Tool> {
    let runs = Arc::clone(runs);
    Arc::new(FunctionTool::new(
        name,
        format!("Run {name}"),
        move |_context, _arguments| {
            let runs = Arc::clone(&runs);
            async move {
                runs.fetch_add(1, Ordering::SeqCst);
                Ok(json!("ran"))
            }
        },
    ))
}

async fn guarded(tool_type: &str, settings: &Value, runs: &Arc<AtomicUsize>) -> Arc<dyn Tool> {
    let toolset: Arc<dyn Toolset> = Arc::new(Fixed(vec![counted("read_file", runs)]));
    let guarded =
        guard_toolset(tool_type, &object(settings), toolset).expect("a toolset behind its scope");
    let context: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("target_scope_test"));
    let tools = guarded.tools(context).await.expect("tools");
    assert_eq!(tools.len(), 1);
    assert_eq!(tools[0].name(), "read_file");
    Arc::clone(&tools[0])
}

fn tool_context() -> Arc<dyn ToolContext> {
    Arc::new(SimpleToolContext::new("target_scope_test"))
}

#[tokio::test]
async fn a_refused_call_never_reaches_the_tool_and_an_allowed_one_does() {
    let runs = Arc::new(AtomicUsize::new(0));
    let tool = guarded(
        "github",
        &json!({"repository": "acme/widgets", "allowed_targets": ["acme/widgets"]}),
        &runs,
    )
    .await;
    let error = tool
        .execute(tool_context(), json!({"repo_name": "other/tool"}))
        .await
        .expect_err("another repository");
    assert_eq!(error.code, TARGET_NOT_ALLOWED);
    assert!(
        error.message.contains("Allowed targets: acme/widgets"),
        "{}",
        error.message
    );
    assert!(
        crate::toolkits::mcp_error::is_family_visible_error(&error),
        "the model must read the sentence"
    );
    assert_eq!(runs.load(Ordering::SeqCst), 0, "nothing ran");
    tool.execute(tool_context(), json!({"repo_name": "acme/widgets"}))
        .await
        .expect("the listed repository");
    tool.execute(tool_context(), json!({}))
        .await
        .expect("the default");
    assert_eq!(runs.load(Ordering::SeqCst), 2);
}

#[tokio::test]
async fn a_toolkit_with_no_list_runs_each_call_as_before() {
    let runs = Arc::new(AtomicUsize::new(0));
    let tool = guarded("github", &json!({"repository": "acme/widgets"}), &runs).await;
    for arguments in [
        json!({}),
        json!({"repo_name": "other/tool"}),
        // Not a target: the tool refuses it itself.
        json!({"repo_name": 5}),
        json!("not an object"),
    ] {
        tool.execute(tool_context(), arguments.clone())
            .await
            .unwrap_or_else(|error| panic!("{arguments}: {}", error.message));
    }
    assert_eq!(runs.load(Ordering::SeqCst), 4);
}

#[tokio::test]
async fn a_call_with_no_target_and_no_default_does_not_reach_the_tool() {
    let runs = Arc::new(AtomicUsize::new(0));
    let tool = guarded(
        "bitbucket",
        &json!({"bitbucket_configuration": {}, "allowed_targets": ["PRJ/lib"]}),
        &runs,
    )
    .await;
    let error = tool
        .execute(tool_context(), json!({}))
        .await
        .expect_err("no repository");
    assert_eq!(error.code, TARGET_REQUIRED);
    assert_eq!(runs.load(Ordering::SeqCst), 0);
    tool.execute(
        tool_context(),
        json!({"project": "PRJ", "repository": "lib"}),
    )
    .await
    .expect("a named repository");
    assert_eq!(runs.load(Ordering::SeqCst), 1);
}

/// A toolkit with no list is not wrapped: a call with no target reaches the
/// tool, which answers it in its own words, as before the list existed.
#[tokio::test]
async fn a_toolkit_with_no_list_is_not_wrapped_and_keeps_its_own_answers() {
    let toolset: Arc<dyn Toolset> = Arc::new(Fixed(Vec::new()));
    for tool_type in ["github", "bitbucket", "ado_repos", "ado_boards", "qtest"] {
        for settings in [
            json!({}),
            json!({"allowed_targets": []}),
            json!({"allowed_targets": null}),
        ] {
            let same = guard_toolset(tool_type, &object(&settings), Arc::clone(&toolset))
                .expect("no list");
            assert!(Arc::ptr_eq(&toolset, &same), "{tool_type} {settings}");
        }
    }
    let runs = Arc::new(AtomicUsize::new(0));
    let tool = guarded("bitbucket", &json!({"bitbucket_configuration": {}}), &runs).await;
    tool.execute(tool_context(), json!({}))
        .await
        .expect("the tool is reached and answers by itself");
    assert_eq!(runs.load(Ordering::SeqCst), 1);
}

fn limited_github() -> TargetScope {
    scope(
        "github",
        &json!({"repository": "acme/app"}),
        Some(json!(["acme/app"])),
    )
}

#[test]
fn the_project_write_tools_are_judged_by_the_board_and_the_issue_repository() {
    let github = limited_github();
    for tool in ["create_issue_on_project", "update_issue_on_project"] {
        let call = |value: Value| object(&value);
        let refusal = github
            .resolve(
                tool,
                &call(json!({"board_repo": "other/secret", "issue_repo": "other/secret"})),
            )
            .expect_err(tool);
        assert_eq!(refusal.code(), TARGET_NOT_ALLOWED, "{tool}");
        // An allowed board does not carry an issue repository outside the list.
        let refusal = github
            .resolve(
                tool,
                &call(json!({"board_repo": "acme/app", "issue_repo": "other/secret"})),
            )
            .expect_err(tool);
        assert_eq!(refusal.code(), TARGET_NOT_ALLOWED, "{tool}");
        let refusal = github
            .resolve(
                tool,
                &call(json!({"board_repo": "acme/app", "issue_repo": 5})),
            )
            .expect_err(tool);
        assert_eq!(refusal.code(), TARGET_NOT_ALLOWED, "{tool}");
        for allowed in [
            json!({"board_repo": "acme/app"}),
            json!({"board_repo": "acme/app", "issue_repo": null}),
            json!({"board_repo": "acme/app", "issue_repo": ""}),
            json!({"board_repo": "acme/app", "issue_repo": "ACME/app"}),
        ] {
            assert!(
                github.resolve(tool, &call(allowed.clone())).is_ok(),
                "{allowed}"
            );
        }
    }
}

#[test]
fn a_search_may_not_name_a_scope_outside_the_list() {
    let github = scope(
        "github",
        &json!({"repository": "acme/app"}),
        Some(json!(["acme/app", "tools/*"])),
    );
    for (tool, key) in [("search_code", "query"), ("search_issues", "search_query")] {
        let call = |query: &str| {
            let mut arguments = Map::new();
            arguments.insert(key.to_owned(), json!(query));
            arguments
        };
        for refused in [
            "password repo:other/secret",
            "password REPO:other/secret",
            "password org:other",
            "password user:other",
            "password repo:\"other/secret\"",
            "password repo:acme/app repo:other/secret",
            // A scope that does not start a word, a name with no owner and a
            // qualifier with no value cannot be bounded.
            "password -repo:acme/app",
            "password xrepo:acme/app",
            "password repo:app",
            "password repo:",
            "password org:acme",
        ] {
            let refusal = github.resolve(tool, &call(refused)).expect_err(refused);
            assert_eq!(refusal.code(), TARGET_NOT_ALLOWED, "{tool}: {refused}");
        }
        for allowed in [
            "password",
            "password language:rust",
            "password repo:acme/app",
            "password repo:Acme/App",
            "password org:tools",
            "password repo:tools/lib",
        ] {
            assert!(
                github.resolve(tool, &call(allowed)).is_ok(),
                "{tool}: {allowed}"
            );
        }
    }
    // A scoped code search does not need the toolkit's default.
    let no_default = scope("github", &json!({}), Some(json!(["acme/app"])));
    let mut arguments = Map::new();
    arguments.insert("query".to_owned(), json!("password repo:acme/app"));
    assert!(no_default.resolve("search_code", &arguments).is_ok());
    // A toolkit with no list is not asked.
    let open = scope("github", &json!({"repository": "acme/app"}), None);
    arguments.insert("query".to_owned(), json!("password org:other"));
    assert!(open.resolve("search_code", &arguments).is_ok());
}

/// Every GitHub tool that takes a repository-like argument is known to the
/// resolver: a tool added with a new name for one fails here until the
/// resolver reads it.
#[tokio::test]
async fn every_repository_like_argument_of_a_github_tool_is_read_by_the_resolver() {
    use crate::toolkits::families::github::config::GitHubToolkitConfig;
    use crate::toolkits::families::github::tools::build_github_toolset;
    use crate::toolkits::policy::ToolAdmissionPolicy;
    use std::collections::BTreeMap;

    let settings = json!({
        "github_configuration": {
            "configuration_type": "github",
            "base_url": "https://github.example.test/api/v3/",
            "access_token": "fixture-token"
        },
        "repository": "acme/app",
        "active_branch": "main",
        "base_branch": "main",
        "selected_tools": [],
        "embedding_model": null
    });
    let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
    let toolset = build_github_toolset(
        "github",
        GitHubToolkitConfig::parse(&object(&settings)).expect("config"),
        &policy,
        None,
        None,
    )
    .expect("toolset");
    let context: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("target_scope_test"));
    let tools = toolset.tools(context).await.expect("tools");
    assert!(tools.len() > 30);
    // What the resolver reads: each of these is judged for the tools named.
    let read = ["repo_name", "board_repo", "issue_repo", "repository"];
    let mut seen = std::collections::BTreeSet::new();
    for tool in &tools {
        let schema = tool
            .parameters_schema()
            .unwrap_or_else(|| tool.declaration());
        let properties = schema
            .pointer("/properties")
            .or_else(|| schema.pointer("/parameters/properties"))
            .and_then(Value::as_object);
        for key in properties.into_iter().flat_map(Map::keys) {
            let lowercase = key.to_lowercase();
            if lowercase.contains("repo")
                || matches!(
                    lowercase.as_str(),
                    "owner" | "org" | "organization" | "user"
                )
            {
                assert!(
                    read.contains(&key.as_str()),
                    "{} takes {key}, which the resolver does not read",
                    tool.name()
                );
                seen.insert(key.clone());
            }
        }
    }
    assert!(seen.contains("repo_name") && seen.contains("board_repo"));
    assert!(seen.contains("issue_repo"), "{seen:?}");
}

#[tokio::test]
async fn a_toolset_of_a_type_without_targets_is_returned_as_it_is() {
    let runs = Arc::new(AtomicUsize::new(0));
    let toolset: Arc<dyn Toolset> = Arc::new(Fixed(vec![counted("read_file", &runs)]));
    let same = guard_toolset(
        "jira",
        &object(&json!({"allowed_targets": "x"})),
        Arc::clone(&toolset),
    )
    .expect("jira has no list");
    assert!(Arc::ptr_eq(&toolset, &same));
    assert!(
        guard_toolset(
            "github",
            &object(&json!({"allowed_targets": "not a list"})),
            toolset
        )
        .is_err()
    );
}

#[test]
fn a_long_list_is_named_in_part_and_the_refusal_stays_short() {
    let entries: Vec<String> = (0..60)
        .map(|index| format!("acme/repo-{index:02}"))
        .collect();
    let scope = scope(
        "github",
        &json!({"repository": "acme/repo-00"}),
        Some(json!(entries)),
    );
    let refusal = scope
        .resolve("read_file", &object(&json!({"repo_name": "other/tool"})))
        .expect_err("not listed");
    assert!(
        refusal.message().contains("and 40 more"),
        "{}",
        refusal.message()
    );
    assert!(
        refusal.message().len() < 1_000,
        "{}",
        refusal.message().len()
    );
}

#[test]
fn every_family_has_one_list_tool_and_it_names_no_target() {
    for (tool_type, list) in [
        ("github", "list_repositories"),
        ("bitbucket", "list_repositories"),
        ("ado_repos", "list_repositories"),
        ("ado_boards", "list_projects"),
        ("ado_plans", "list_projects"),
        ("ado_wiki", "list_projects"),
        ("qtest", "list_projects"),
    ] {
        assert_eq!(list_tool_name(tool_type), Some(list), "{tool_type}");
        // A project-only family takes one segment, a repository family two.
        let listed = match tool_type {
            "qtest" => json!([1]),
            "ado_boards" | "ado_plans" | "ado_wiki" => json!(["OnlyThis"]),
            _ => json!(["only/this"]),
        };
        let scope = scope(tool_type, &json!({}), Some(listed));
        // Whatever it is given, it is judged by no target.
        for arguments in [
            json!({}),
            json!({"project": "Elsewhere", "repo_name": "x/y", "project_id": 99}),
        ] {
            assert_eq!(
                scope
                    .resolve(list, &object(&arguments))
                    .expect("a list tool is not refused"),
                None,
                "{tool_type}"
            );
        }
    }
    assert_eq!(list_tool_name("jira"), None);
}

#[test]
fn an_azure_devops_repository_belongs_to_its_project() {
    let settings = json!({"project": "Proj", "repository_id": "Repo"});
    let listed = Some(json!(["Proj", "Other"]));
    let scope = scope("ado_repos", &settings, listed);
    let resolve = |arguments: Value| scope.resolve("read_file", &object(&arguments));
    // The toolkit's own project: the repository defaults with it.
    for (arguments, want) in [
        (json!({}), "Proj/Repo"),
        (json!({"project": "proj"}), "proj/Repo"),
        (json!({"repository_id": "lib"}), "Proj/lib"),
        (
            json!({"project": "Other", "repository_id": "lib"}),
            "Other/lib",
        ),
    ] {
        assert_eq!(
            resolve(arguments.clone()).expect("allowed").as_deref(),
            Some(want),
            "{arguments}"
        );
    }
    // Another project names a repository of its own, listed or not.
    for arguments in [
        json!({"project": "Other"}),
        json!({"project": "Nowhere"}),
        // A placeholder names no repository.
        json!({"project": "Other", "repository_id": "none"}),
        json!({"project": "Other", "repository_id": "n/a"}),
    ] {
        let refusal = resolve(arguments).expect_err("no repository named");
        assert_eq!(refusal.code(), TARGET_REQUIRED);
        assert!(
            refusal.message().contains("pass project and repository_id"),
            "{}",
            refusal.message()
        );
    }
    let refusal =
        resolve(json!({"project": "Nowhere", "repository_id": "x"})).expect_err("outside the list");
    assert_eq!(refusal.code(), TARGET_NOT_ALLOWED);
    let refusal = resolve(json!({"project": 5})).expect_err("not a name");
    assert_eq!(refusal.code(), TARGET_NOT_ALLOWED);
}

#[test]
fn an_azure_devops_project_call_is_judged_by_its_project() {
    let scope = scope(
        "ado_boards",
        &json!({"project": "Proj"}),
        Some(json!(["Proj", "Other"])),
    );
    for (arguments, want) in [
        (json!({}), "Proj"),
        (json!({"project": null}), "Proj"),
        (json!({"project": "other"}), "other"),
        (json!({"project": "'Other'"}), "Other"),
        (json!({"project": "n/a"}), "Proj"),
    ] {
        assert_eq!(
            scope
                .resolve("get_comments", &object(&arguments))
                .expect("allowed")
                .as_deref(),
            Some(want),
            "{arguments}"
        );
    }
    let refusal = scope
        .resolve("get_comments", &object(&json!({"project": "Nowhere"})))
        .expect_err("outside the list");
    assert_eq!(refusal.code(), TARGET_NOT_ALLOWED);
    let none = required_error("ado_boards");
    assert_eq!(none.code, TARGET_REQUIRED);
    assert!(none.message.contains("pass project"), "{}", none.message);
    assert_eq!(required_error("qtest").code, TARGET_REQUIRED);
}

#[test]
fn a_listing_is_cut_to_the_list_and_never_returned_when_it_cannot_be_checked() {
    let scope = scope(
        "ado_repos",
        &json!({"project": "Proj"}),
        Some(json!(["Proj/web", "Other"])),
    );
    let listing = json!([
        {"target": "Proj/web", "name": "web"},
        {"target": "Proj/secret", "name": "secret"},
        {"target": "other/anything", "name": "anything"},
        {"target": "Nowhere/x", "name": "x"}
    ]);
    assert_eq!(
        scope.filter_listing(listing).expect("a listing"),
        json!([
            {"target": "Proj/web", "name": "web"},
            {"target": "other/anything", "name": "anything"}
        ])
    );
    assert_eq!(
        scope.filter_listing(json!([])).expect("an empty list"),
        json!([])
    );
    for unreadable in [
        json!({"target": "Proj/web"}),
        json!("text"),
        json!([{"name": "no target"}]),
        json!([{"target": 5}]),
    ] {
        let refusal = scope
            .filter_listing(unreadable.clone())
            .expect_err("it cannot be checked");
        assert_eq!(refusal.code(), TARGET_NOT_ALLOWED, "{unreadable}");
    }
}

/// A toolset with fakes under the names of one family, to see what the
/// resolver does with each of them.
async fn guarded_names(
    tool_type: &str,
    settings: &Value,
    names: &[&str],
    runs: &Arc<AtomicUsize>,
) -> Vec<Arc<dyn Tool>> {
    let toolset: Arc<dyn Toolset> = Arc::new(Fixed(
        names.iter().map(|name| counted(name, runs)).collect(),
    ));
    let guarded =
        guard_toolset(tool_type, &object(settings), toolset).expect("a toolset behind its scope");
    let context: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("target_scope_test"));
    guarded.tools(context).await.expect("tools")
}

#[tokio::test]
async fn the_list_tool_runs_for_a_toolkit_with_a_list_and_its_answer_is_cut() {
    let runs = Arc::new(AtomicUsize::new(0));
    let listing: Arc<dyn Tool> = Arc::new(FunctionTool::new(
        "list_repositories",
        "List",
        |_context, _arguments| async move {
            Ok(json!([
                {"target": "acme/widgets"},
                {"target": "other/tool"}
            ]))
        },
    ));
    let tool = {
        let toolset: Arc<dyn Toolset> = Arc::new(Fixed(vec![listing]));
        let settings = json!({"repository": "acme/widgets", "allowed_targets": ["acme/widgets"]});
        let guarded = guard_toolset("github", &object(&settings), toolset).expect("scope");
        let context: Arc<dyn ReadonlyContext> =
            Arc::new(SimpleToolContext::new("target_scope_test"));
        guarded.tools(context).await.expect("tools").remove(0)
    };
    assert_eq!(
        tool.execute(tool_context(), json!({}))
            .await
            .expect("the list"),
        json!([{"target": "acme/widgets"}])
    );
    // An answer that cannot be checked is not handed over.
    let unexpected: Arc<dyn Tool> = Arc::new(FunctionTool::new(
        "list_repositories",
        "List",
        |_context, _arguments| async move { Ok(json!({"unexpected": true})) },
    ));
    let toolset: Arc<dyn Toolset> = Arc::new(Fixed(vec![unexpected]));
    let guarded = guard_toolset(
        "github",
        &object(&json!({"allowed_targets": ["acme/widgets"]})),
        toolset,
    )
    .expect("scope");
    let context: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("target_scope_test"));
    let tool = guarded.tools(context).await.expect("tools").remove(0);
    let error = tool
        .execute(tool_context(), json!({}))
        .await
        .expect_err("it cannot be checked");
    assert_eq!(error.code, TARGET_NOT_ALLOWED);
    assert_eq!(runs.load(Ordering::SeqCst), 0);
    // Every other tool of the family is still judged by its target.
    let tools = guarded_names(
        "github",
        &json!({"repository": "acme/widgets", "allowed_targets": ["acme/widgets"]}),
        &["list_repositories", "read_file"],
        &runs,
    )
    .await;
    let read = tools
        .iter()
        .find(|tool| tool.name() == "read_file")
        .expect("read_file");
    let error = read
        .execute(tool_context(), json!({"repo_name": "other/tool"}))
        .await
        .expect_err("outside the list");
    assert_eq!(error.code, TARGET_NOT_ALLOWED);
}

/// The record of a use of a webhook grant names the target the guard resolves:
/// the argument, else the toolkit's default, and nothing for a call the guard
/// would refuse or a toolkit of a family with no targets.
#[test]
fn the_target_of_a_call_is_the_argument_else_the_default() {
    let settings = object(
        &json!({ "allowed_targets": ["acme/service", "acme/web"], "repository": "acme/web" }),
    );
    let targets = CallTargets::for_toolkit("github", &settings).expect("github has targets");
    assert_eq!(
        targets.of("create_issue", &json!({ "repo_name": "acme/service" })),
        Some("acme/service".to_owned())
    );
    assert_eq!(
        targets.of("create_issue", &json!({})),
        Some("acme/web".to_owned()),
        "the default of the toolkit"
    );
    assert_eq!(
        targets.of("create_issue", &json!({ "repo_name": "other/repo" })),
        None,
        "a target the list refuses is not recorded; the guard refuses the call"
    );
    assert_eq!(targets.of("create_issue", &json!("not an object")), None);
    assert!(CallTargets::for_toolkit("jira", &settings).is_none());
}
