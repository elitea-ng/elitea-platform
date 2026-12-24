//! The per-call project and repository of the Azure DevOps tools (#2282,
//! #4584): the argument, the toolkit's default, none, and a target outside the
//! allowed list, for every tool of the four families.

use std::sync::Arc;

use adk_core::{ReadonlyContext, Tool, Toolset};
use reqwest::StatusCode;
use serde_json::{Map, Value, json};

use super::ado_test_support::{
    FixtureTransport, client, collection, context, ok, policy, settings, status, tool,
};
use super::families::ado::client::{AdoClient, AdoTransport};
use super::families::ado::toolset::AdoToolKind;
use super::families::ado_boards::client::AdoBoardsClient;
use super::families::ado_boards::tools::{AdoBoardsToolKind, build_with_client as boards_toolset};
use super::families::ado_plans::client::AdoPlansClient;
use super::families::ado_plans::tools::{AdoPlansToolKind, build_with_client as plans_toolset};
use super::families::ado_repos::client::AdoReposClient;
use super::families::ado_repos::config::AdoReposToolkitConfig;
use super::families::ado_repos::tools::{AdoReposToolKind, build_with_client as repos_toolset};
use super::families::ado_wiki::client::AdoWikiClient;
use super::families::ado_wiki::tools::{AdoWikiToolKind, build_with_client as wiki_toolset};
use super::target_scope::{TARGET_NOT_ALLOWED, TARGET_REQUIRED, guard_toolset, list_tool_name};

const DEFAULT: &str = "Fabrikam Fiber";

/// One family's toolset over a recording transport.
struct Built {
    tool_type: &'static str,
    toolset: Arc<dyn Toolset>,
    /// The settings the toolset was built from, with the allowed list.
    settings: Map<String, Value>,
    /// Every tool the family serves without the host tools.
    names: Vec<&'static str>,
    /// The family's list tool.
    list: &'static str,
}

fn kind_names<K: AdoToolKind>(kinds: &[K]) -> Vec<&'static str> {
    kinds.iter().map(|kind| kind.name()).collect()
}

fn build(tool_type: &'static str, extra: &Value, transport: &Arc<FixtureTransport>) -> Built {
    let (toolset, names): (Arc<dyn Toolset>, Vec<&'static str>) = match tool_type {
        "ado_boards" => {
            let (ado, family) = client(extra, Arc::clone(transport));
            let toolset = boards_toolset(
                "boards",
                &[],
                &policy(&[]),
                Arc::new(AdoBoardsClient::with_client(ado, family.limit)),
            )
            .expect("boards toolset");
            (Arc::new(toolset), kind_names(&AdoBoardsToolKind::ALL))
        }
        "ado_plans" => {
            let (ado, _) = client(extra, Arc::clone(transport));
            let toolset = plans_toolset(
                "plans",
                &[],
                &policy(&[]),
                Arc::new(AdoPlansClient::with_client(ado)),
            )
            .expect("plans toolset");
            (Arc::new(toolset), kind_names(&AdoPlansToolKind::ALL))
        }
        "ado_wiki" => {
            let (ado, _) = client(extra, Arc::clone(transport));
            let toolset = wiki_toolset(
                "wiki",
                &[],
                &policy(&[]),
                Arc::new(AdoWikiClient::with_client(ado, None)),
            )
            .expect("wiki toolset");
            (Arc::new(toolset), kind_names(&AdoWikiToolKind::ALL))
        }
        _ => {
            let (connection, repository) = AdoReposToolkitConfig::parse(&settings(extra))
                .expect("repos configuration")
                .into_parts();
            let shared: Arc<dyn AdoTransport> = transport.clone();
            let toolset = repos_toolset(
                "repos",
                &[],
                &policy(&[]),
                Arc::new(AdoReposClient::with_client(
                    AdoClient::with_transport(connection, shared),
                    repository,
                )),
            )
            .expect("repos toolset");
            (Arc::new(toolset), kind_names(&AdoReposToolKind::ALL))
        }
    };
    Built {
        tool_type,
        toolset,
        settings: settings(extra),
        names,
        list: list_tool_name(tool_type).expect("a family with targets"),
    }
}

async fn served(toolset: &Arc<dyn Toolset>) -> Vec<Arc<dyn Tool>> {
    let readonly: Arc<dyn ReadonlyContext> = context();
    toolset.tools(readonly).await.expect("ADO tools")
}

/// The toolset behind the resolver of its allowed list, as a run builds it.
async fn guarded(built: &Built) -> Vec<Arc<dyn Tool>> {
    let toolset = guard_toolset(built.tool_type, &built.settings, Arc::clone(&built.toolset))
        .expect("a readable list");
    served(&toolset).await
}

fn families() -> [&'static str; 4] {
    ["ado_boards", "ado_plans", "ado_wiki", "ado_repos"]
}

/// What a tool's own arguments are, for a call that only has to get past the
/// resolver: the tools refuse the rest themselves.
fn no_arguments() -> Value {
    json!({})
}

/// The arguments of the tool that reads with the fewest, so a call reaches the
/// provider; the other tools are given none and refuse them themselves.
fn sample_arguments(name: &str) -> Value {
    match name {
        "get_comments" => json!({"work_item_id":5}),
        "get_test_plan" => json!({"plan_id":0}),
        "get_wiki" => json!({"wiki_identified":"W"}),
        _ => json!({}),
    }
}

fn quiet() -> Arc<FixtureTransport> {
    FixtureTransport::new(|_, _| ok(json!({})))
}

fn silent() -> Arc<FixtureTransport> {
    FixtureTransport::new(|request, _| panic!("a refused call sent {}", request.path))
}

/// The one test per family that fails when a tool is added without the
/// resolver: every tool but the family's list takes the project (and, for
/// repositories, the repository) the resolver reads, and the list takes none.
#[tokio::test]
async fn every_tool_of_each_family_takes_the_target_the_resolver_reads() {
    for tool_type in families() {
        let built = build(tool_type, &json!({"repository_id":"web"}), &quiet());
        let tools = served(&built.toolset).await;
        assert_eq!(tools.len(), built.names.len(), "{tool_type}");
        let mut listed = 0;
        for tool in &tools {
            let schema = tool.parameters_schema().expect("a schema");
            let properties = schema["properties"].as_object().expect("properties");
            let is_list = tool.name() == built.list;
            listed += usize::from(is_list);
            assert_eq!(
                properties.contains_key("project"),
                !is_list || built.list == "list_repositories",
                "{tool_type}/{}",
                tool.name()
            );
            assert_eq!(
                properties.contains_key("repository_id"),
                tool_type == "ado_repos" && !is_list,
                "{tool_type}/{}",
                tool.name()
            );
            // Nothing the model could pass is required of it by the schema.
            for key in ["project", "repository_id"] {
                let required = schema["required"].as_array().cloned().unwrap_or_default();
                assert!(
                    !required.contains(&json!(key)),
                    "{tool_type}/{} requires {key}",
                    tool.name()
                );
            }
        }
        assert_eq!(listed, 1, "{tool_type} serves its list tool once");
    }
}

/// The argument: a call that names a project runs in it, and never in the
/// toolkit's.
#[tokio::test]
async fn a_call_runs_in_the_project_it_names_and_not_in_the_toolkits() {
    for tool_type in families() {
        let transport = quiet();
        let built = build(tool_type, &json!({"repository_id":"web"}), &transport);
        let tools = served(&built.toolset).await;
        for name in &built.names {
            if *name == built.list && *name != "list_repositories" {
                continue;
            }
            let mut arguments = sample_arguments(name);
            arguments["project"] = json!("Other");
            if tool_type == "ado_repos" && *name != "list_repositories" {
                arguments["repository_id"] = json!("lib");
            }
            // The tool may refuse the rest of its arguments; where it runs,
            // it runs in the named project.
            let _ = tool(&tools, name).execute(context(), arguments).await;
        }
        let requests = transport.requests();
        assert!(!requests.is_empty(), "{tool_type}");
        for request in &requests {
            assert!(
                !request.path.contains(DEFAULT),
                "{tool_type}: {} ran in the toolkit's project",
                request.path
            );
        }
        assert!(
            requests
                .iter()
                .any(|request| request.path.starts_with("/contoso/Other/")),
            "{tool_type}: nothing ran in the named project"
        );
    }
}

/// The default: a call that names none runs in the toolkit's own.
#[tokio::test]
async fn a_call_that_names_no_project_runs_in_the_toolkits() {
    let transport = FixtureTransport::new(|request, _| {
        assert!(request.path.starts_with("/contoso/"), "{}", request.path);
        ok(json!({"comments":[], "count":0, "value":[]}))
    });
    let boards = build("ado_boards", &json!({}), &transport);
    let tools = served(&boards.toolset).await;
    let _ = tool(&tools, "get_comments")
        .execute(context(), json!({"work_item_id":5}))
        .await;
    let _ = tool(&tools, "get_comments")
        .execute(context(), json!({"work_item_id":5,"project":null}))
        .await;
    let _ = tool(&tools, "get_comments")
        .execute(context(), json!({"work_item_id":5,"project":"none"}))
        .await;
    let _ = tool(&tools, "get_comments")
        .execute(
            context(),
            json!({"work_item_id":5,"project":"fabrikam fiber"}),
        )
        .await;
    let requests = transport.requests();
    assert!(requests.len() >= 4, "{requests:?}");
    for request in &requests {
        assert_eq!(
            request.path,
            format!("/contoso/{DEFAULT}/_apis/wit/workItems/5/comments")
        );
    }
}

/// A repository belongs to its project: another project needs a repository of
/// its own, the toolkit's default repository is not carried over.
#[tokio::test]
async fn the_default_repository_belongs_to_the_default_project() {
    let transport = FixtureTransport::new(|request, _| {
        if request.path.ends_with("/_apis/git/repositories/lib") {
            return ok(json!({"name":"lib","defaultBranch":"refs/heads/develop"}));
        }
        ok(json!({"value":[],"count":0}))
    });
    let built = build("ado_repos", &json!({"repository_id":"web"}), &transport);
    let tools = served(&built.toolset).await;
    let error = tool(&tools, "list_branches_in_repo")
        .execute(context(), json!({"project":"Other"}))
        .await
        .expect_err("another project names its own repository");
    assert_eq!(error.code, TARGET_REQUIRED);
    assert!(transport.requests().is_empty());
    let _ = tool(&tools, "list_branches_in_repo")
        .execute(context(), json!({"project":"Other","repository_id":"lib"}))
        .await;
    let _ = tool(&tools, "list_branches_in_repo")
        .execute(context(), json!({"repository_id":"lib"}))
        .await;
    let _ = tool(&tools, "list_branches_in_repo")
        .execute(context(), json!({}))
        .await;
    let paths: Vec<String> = transport
        .requests()
        .iter()
        .map(|request| request.path.clone())
        .collect();
    assert_eq!(
        paths,
        [
            // The other project's repository is read once, for its default
            // branch, and its branches follow.
            "/contoso/Other/_apis/git/repositories/lib",
            "/contoso/Other/_apis/git/repositories/lib/stats/branches",
            // The same repository name in the toolkit's own project.
            "/contoso/Fabrikam Fiber/_apis/git/repositories/lib",
            "/contoso/Fabrikam Fiber/_apis/git/repositories/lib/stats/branches",
            "/contoso/Fabrikam Fiber/_apis/git/repositories/web/stats/branches",
        ]
    );
}

/// None: a toolkit with no project (and no repository) refuses a call that
/// names none, before anything is sent, in the resolver's words.
#[tokio::test]
async fn a_toolkit_with_no_default_refuses_a_call_that_names_no_target() {
    for tool_type in families() {
        let transport = silent();
        let built = build(
            tool_type,
            &json!({"project":null,"repository_id":null}),
            &transport,
        );
        let tools = served(&built.toolset).await;
        for name in &built.names {
            if *name == built.list && *name != "list_repositories" {
                continue;
            }
            let error = tool(&tools, name)
                .execute(context(), no_arguments())
                .await
                .expect_err("no project is named");
            assert_eq!(error.code, TARGET_REQUIRED, "{tool_type}/{name}");
            assert!(
                error.message.contains("project"),
                "{tool_type}/{name}: {}",
                error.message
            );
        }
    }
    // A repository tool names both halves.
    let transport = silent();
    let built = build(
        "ado_repos",
        &json!({"project":null,"repository_id":null}),
        &transport,
    );
    let tools = served(&built.toolset).await;
    let error = tool(&tools, "read_file")
        .execute(context(), json!({"project":"Other","file_path":"a"}))
        .await
        .expect_err("no repository is named");
    assert_eq!(error.code, TARGET_REQUIRED);
}

/// Outside the list: a target that is not on the list never reaches the
/// tool, for every tool; the toolkit's own and a listed one do.
#[tokio::test]
async fn a_target_outside_the_allowed_list_never_reaches_a_tool() {
    for tool_type in families() {
        let transport = silent();
        let list = if tool_type == "ado_repos" {
            json!(["Allowed/web", "Allowed2"])
        } else {
            json!(["Allowed", "Allowed2"])
        };
        let built = build(
            tool_type,
            &json!({"project":"Allowed","repository_id":"web","allowed_targets":list}),
            &transport,
        );
        let tools = guarded(&built).await;
        assert_eq!(tools.len(), built.names.len(), "{tool_type}");
        for name in &built.names {
            if *name == built.list {
                continue;
            }
            let outside = if tool_type == "ado_repos" {
                // A repository is named with its project: a project alone
                // names none.
                vec![
                    json!({"project":"Outside","repository_id":"web"}),
                    json!({"project":"Allowed","repository_id":"other"}),
                ]
            } else {
                vec![json!({"project":"Outside"})]
            };
            for arguments in outside {
                let error = tool(&tools, name)
                    .execute(context(), arguments.clone())
                    .await
                    .expect_err("outside the list");
                assert_eq!(
                    error.code, TARGET_NOT_ALLOWED,
                    "{tool_type}/{name} {arguments}"
                );
            }
        }
    }
}

/// Inside the list: the default and a listed target pass the resolver, and a
/// pattern of one project covers the repositories of it.
#[tokio::test]
async fn the_default_and_a_listed_target_pass_the_resolver() {
    for tool_type in families() {
        let transport = quiet();
        let built = build(
            tool_type,
            &json!({"project":"Allowed","repository_id":"web","allowed_targets":["Allowed","Second"]}),
            &transport,
        );
        let tools = guarded(&built).await;
        for name in &built.names {
            if *name == built.list {
                continue;
            }
            for arguments in [
                json!({}),
                json!({"project":"allowed"}),
                json!({"project":"Second","repository_id":"lib"}),
            ] {
                // The tool may refuse its own arguments; the resolver does not.
                if let Err(error) = tool(&tools, name)
                    .execute(context(), arguments.clone())
                    .await
                {
                    assert_ne!(
                        error.code, TARGET_NOT_ALLOWED,
                        "{tool_type}/{name} {arguments}"
                    );
                    assert_ne!(
                        error.code, TARGET_REQUIRED,
                        "{tool_type}/{name} {arguments}"
                    );
                }
            }
        }
    }
}

/// With a list and no default of the toolkit's own, a call names its target.
#[tokio::test]
async fn a_list_without_a_default_asks_every_call_to_name_its_target() {
    for tool_type in families() {
        let transport = silent();
        let built = build(
            tool_type,
            &json!({"project":null,"repository_id":null,"allowed_targets":["Allowed"]}),
            &transport,
        );
        let tools = guarded(&built).await;
        for name in &built.names {
            if *name == built.list {
                continue;
            }
            let error = tool(&tools, name)
                .execute(context(), no_arguments())
                .await
                .expect_err("no target");
            assert_eq!(error.code, TARGET_REQUIRED, "{tool_type}/{name}");
        }
    }
}

/// The list tools: the answer carries each target, and a toolkit with a list
/// sees only the targets on it.
#[tokio::test]
async fn the_list_tools_answer_with_targets_and_the_list_cuts_them() {
    let projects = json!([
        {"id":"1","name":"Allowed","description":"first"},
        {"id":"2","name":"Hidden"},
        {"id":"3","name":"Second"}
    ]);
    for tool_type in ["ado_boards", "ado_plans", "ado_wiki"] {
        let answer = projects.clone();
        let transport = FixtureTransport::new(move |request, _| {
            assert_eq!(request.path, "/contoso/_apis/projects");
            assert_eq!(request.query_value("$top"), Some("100"));
            collection(&answer)
        });
        let built = build(
            tool_type,
            &json!({"project":null,"allowed_targets":["Allowed","Second"]}),
            &transport,
        );
        let all = served(&built.toolset).await;
        let listing = tool(&all, "list_projects")
            .execute(context(), json!({}))
            .await
            .expect("the unfiltered list");
        let targets = |value: &Value| -> Vec<String> {
            value
                .as_array()
                .expect("an array")
                .iter()
                .map(|entry| entry["target"].as_str().expect("a target").to_owned())
                .collect()
        };
        assert_eq!(
            targets(&listing),
            ["Allowed", "Hidden", "Second"],
            "{tool_type}"
        );
        let limited = guarded(&built).await;
        let listing = tool(&limited, "list_projects")
            .execute(context(), json!({}))
            .await
            .expect("the list the toolkit may see");
        assert_eq!(targets(&listing), ["Allowed", "Second"], "{tool_type}");
        // The list takes no argument, so there is no project to name.
        assert!(
            tool(&all, "list_projects")
                .execute(context(), json!({"project":"Allowed"}))
                .await
                .is_err(),
            "{tool_type}"
        );
    }
}

#[tokio::test]
async fn list_repositories_answers_project_and_repository_and_the_list_cuts_it() {
    let transport = FixtureTransport::new(|request, _| {
        assert_eq!(request.path, "/contoso/Allowed/_apis/git/repositories");
        collection(&json!([
            {"id":"a","name":"web","defaultBranch":"refs/heads/main","project":{"name":"Allowed"}},
            {"id":"b","name":"lib","project":{"name":"Allowed"}},
            {"id":"c","name":"secret","project":{"name":"Allowed"}}
        ]))
    });
    let built = build(
        "ado_repos",
        &json!({"project":"Allowed","repository_id":null,"allowed_targets":["Allowed/web","Allowed/lib"]}),
        &transport,
    );
    let all = served(&built.toolset).await;
    let listing = tool(&all, "list_repositories")
        .execute(context(), json!({}))
        .await
        .expect("the unfiltered list");
    assert_eq!(listing.as_array().expect("an array").len(), 3);
    assert_eq!(
        listing[0],
        json!({"target":"Allowed/web","name":"web","id":"a","default_branch":"main"})
    );
    assert_eq!(listing[1]["default_branch"], "");
    let limited = guarded(&built).await;
    let listing = tool(&limited, "list_repositories")
        .execute(context(), json!({"project":"Allowed"}))
        .await
        .expect("the list the toolkit may see");
    let targets: Vec<&str> = listing
        .as_array()
        .expect("an array")
        .iter()
        .filter_map(|entry| entry["target"].as_str())
        .collect();
    assert_eq!(targets, ["Allowed/web", "Allowed/lib"]);
}

#[tokio::test]
async fn a_failed_list_is_the_providers_failure_not_an_empty_list() {
    for code in [
        StatusCode::UNAUTHORIZED,
        StatusCode::FORBIDDEN,
        StatusCode::NOT_FOUND,
        StatusCode::TOO_MANY_REQUESTS,
    ] {
        let transport = FixtureTransport::new(move |_, _| status(code, None));
        let built = build("ado_boards", &json!({"project":null}), &transport);
        let tools = served(&built.toolset).await;
        let answer = tool(&tools, "list_projects")
            .execute(context(), json!({}))
            .await;
        assert!(answer.is_err(), "{code}");
    }
    let transport = FixtureTransport::new(|_, _| ok(json!({"count":0,"value":[]})));
    let built = build("ado_boards", &json!({"project":null}), &transport);
    let tools = served(&built.toolset).await;
    assert_eq!(
        tool(&tools, "list_projects")
            .execute(context(), json!({}))
            .await
            .expect("an empty list"),
        json!([])
    );
}

/// A value that is not a name is refused by the tool, before anything is sent.
#[tokio::test]
async fn a_project_that_is_not_a_name_is_refused_before_anything_is_sent() {
    let transport = silent();
    let built = build("ado_boards", &json!({}), &transport);
    let tools = served(&built.toolset).await;
    for project in [json!(7), json!([1]), json!(".."), json!("a\nb")] {
        let result = tool(&tools, "get_comments")
            .execute(context(), json!({"work_item_id":5,"project":project}))
            .await;
        assert!(result.is_err(), "{project}");
    }
}

/// A project or repository is one name: a separator would shift the target the
/// list is read against (the project `P` covers `P/x`), so a name that holds
/// one, or differs only in case from an unlisted one, is outside the list.
#[tokio::test]
async fn a_name_with_a_separator_or_another_case_is_outside_the_list() {
    for tool_type in families() {
        let transport = silent();
        let list = if tool_type == "ado_repos" {
            json!(["Allowed/web"])
        } else {
            json!(["Allowed"])
        };
        let built = build(
            tool_type,
            &json!({"project":"Allowed","repository_id":"web","allowed_targets":list}),
            &transport,
        );
        let tools = guarded(&built).await;
        let name = *built
            .names
            .iter()
            .find(|name| **name != built.list)
            .expect("a tool of the family");
        let mut attempts = vec![
            json!({"project":"Allowed/x","repository_id":"web"}),
            json!({"project":"Allowed/../Outside","repository_id":"web"}),
            json!({"project":"Allowed\\x","repository_id":"web"}),
            json!({"project":"OUTSIDE","repository_id":"web"}),
        ];
        if tool_type == "ado_repos" {
            attempts.push(json!({"project":"Allowed","repository_id":"web/x"}));
        }
        for arguments in attempts {
            let error = tool(&tools, name)
                .execute(context(), arguments.clone())
                .await
                .expect_err("outside the list");
            assert_eq!(error.code, TARGET_NOT_ALLOWED, "{tool_type} {arguments}");
        }
    }
}

/// A repository id resolves in whatever project holds it: a call that names a
/// listed project and the id of a repository of another project is refused,
/// and nothing but the lookup of the repository is sent.
#[tokio::test]
async fn a_repository_id_of_another_project_is_refused() {
    let transport = FixtureTransport::new(|request, _| {
        if request.path.ends_with("/_apis/git/repositories/0f0f0f0f") {
            return ok(json!({
                "name":"web","defaultBranch":"refs/heads/main",
                "project":{"id":"p-2","name":"Outside"}
            }));
        }
        ok(json!({"value":[],"count":0}))
    });
    let built = build(
        "ado_repos",
        &json!({"allowed_targets":["Allowed"]}),
        &transport,
    );
    let tools = guarded(&built).await;
    let result = tool(&tools, "list_branches_in_repo")
        .execute(
            context(),
            json!({"project":"Allowed","repository_id":"0f0f0f0f"}),
        )
        .await;
    assert!(result.is_err());
    assert_eq!(transport.requests().len(), 1);
}
