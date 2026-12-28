//! The list of allowed projects of an Azure DevOps Boards toolkit, applied to
//! the calls that take a work item id and to WIQL (#4650): a work item of an
//! allowed project is served, one of another project (or of a project that
//! cannot be read) is refused with the answer of a project that is not on the
//! list, and nothing is sent first.

use std::sync::Arc;

use adk_core::{AdkError, ReadonlyContext, Tool};
use reqwest::{Method, StatusCode};
use serde_json::{Value, json};

use super::ado_test_support::{
    CapturedRequest, FixtureTransport, client, context, ok, policy, settings, status, tool,
};
use super::attachment_test_support::FakePlatform;
use super::families::ado::client::{AdoClientError, AdoHttpResponse};
use super::families::ado_boards::client::AdoBoardsClient;
use super::families::ado_boards::config::AdoBoardsToolkitConfig;
use super::families::ado_boards::tools::build_with_client;
use super::target_scope::{TARGET_NOT_ALLOWED, guard_toolset};

const OWN: &str = "Fabrikam Fiber";
const OTHER: &str = "Secret Project";
/// Work items of the allowed project, of another project, one that is not
/// found and one that does not say its project.
const IN_LIST: u64 = 5;
const OUTSIDE: u64 = 6;
const NOT_FOUND: u64 = 7;
const NO_PROJECT: u64 = 8;
const ALSO_IN_LIST: u64 = 9;
/// The tools that take two work items, and so are tried with each at either end.
const TWO_ITEM_TOOLS: [&str; 3] = [
    "link_work_items",
    "link_work_items_to_wiki_page",
    "unlink_work_items_from_wiki_page",
];
const REFUSAL_TAIL: &str =
    "Allowed targets: Fabrikam Fiber. Use one of these, or ask the toolkit owner to add it.";

fn project_of(id: &str) -> &'static str {
    if id == OUTSIDE.to_string() {
        OTHER
    } else {
        OWN
    }
}

/// A provider that knows the projects of the work items above.
fn provider(request: &CapturedRequest, _: usize) -> Result<AdoHttpResponse, AdoClientError> {
    if request.method == Method::GET && request.path.contains("/_apis/wit/workitems/") {
        let id = request.path.rsplit('/').next().unwrap_or_default();
        return match id.parse::<u64>().unwrap_or_default() {
            NOT_FOUND => status(StatusCode::NOT_FOUND, None),
            NO_PROJECT => ok(json!({"id":NO_PROJECT,"fields":{}})),
            number => ok(json!({
                "id":number,
                "fields":{"System.TeamProject":project_of(id),"System.Title":"title"}
            })),
        };
    }
    if request.path.ends_with("/_apis/wit/wiql") {
        return ok(json!({"workItems":[
            {"id":IN_LIST},{"id":OUTSIDE},{"id":NO_PROJECT},{"id":ALSO_IN_LIST}
        ]}));
    }
    ok(json!({"id":IN_LIST}))
}

fn silent() -> Arc<FixtureTransport> {
    FixtureTransport::new(|request, _| panic!("a refused call sent {}", request.path))
}

/// The tools of a toolkit as a run serves them: the resolver of the list in
/// front of the family, the host tools served.
async fn served(transport: &Arc<FixtureTransport>, list: bool) -> Vec<Arc<dyn Tool>> {
    let extra = if list {
        json!({"allowed_targets":[OWN]})
    } else {
        json!({})
    };
    let stored = settings(&extra);
    let scope = AdoBoardsToolkitConfig::parse(&stored)
        .expect("configuration")
        .scope();
    let (ado, family) = client(&extra, Arc::clone(transport));
    let platform = FakePlatform::new();
    let boards = AdoBoardsClient::with_client(ado, family.limit)
        .with_scope(scope)
        .with_attachments(Some(platform.host()));
    let toolset =
        build_with_client("boards", &[], &policy(&[]), Arc::new(boards)).expect("toolset");
    let guarded = guard_toolset("ado_boards", &stored, Arc::new(toolset)).expect("a readable list");
    let readonly: Arc<dyn ReadonlyContext> = context();
    guarded.tools(readonly).await.expect("tools")
}

/// One call of every tool that takes a work item id, with `lead` first.
fn calls(lead: u64, follow: u64) -> Vec<(&'static str, Value)> {
    let update = r#"{"fields":{"System.Title":"changed"}}"#;
    vec![
        ("get_work_item", json!({"id":lead})),
        (
            "update_work_item",
            json!({"id":lead.to_string(),"work_item_json":update}),
        ),
        ("delete_work_item", json!({"id":lead})),
        (
            "link_work_items",
            json!({"source_id":lead,"target_id":follow,"link_type":"System.LinkTypes.Related"}),
        ),
        ("get_comments", json!({"work_item_id":lead})),
        (
            "link_work_items_to_wiki_page",
            json!({"work_item_ids":[lead,follow],"wiki_identified":"w","page_name":"/p"}),
        ),
        (
            "unlink_work_items_from_wiki_page",
            json!({"work_item_ids":[lead,follow],"wiki_identified":"w","page_name":"/p"}),
        ),
        (
            "attach_file_to_work_item",
            json!({"work_item_id":lead,"filepath":"/bucket/file.png"}),
        ),
    ]
}

async fn refusal_of(tools: &[Arc<dyn Tool>], name: &str, arguments: Value) -> AdkError {
    tool(tools, name)
        .execute(context(), arguments)
        .await
        .expect_err("the call is refused")
}

/// Only the reads of the projects of work items: nothing was changed.
fn only_project_reads(transport: &FixtureTransport) -> bool {
    transport.requests().iter().all(|request| {
        request.method == Method::GET && request.query_value("fields") == Some("System.TeamProject")
    })
}

#[tokio::test]
async fn a_work_item_of_an_allowed_project_is_served_by_every_tool_that_takes_an_id() {
    for (name, arguments) in calls(IN_LIST, ALSO_IN_LIST) {
        let transport = FixtureTransport::new(provider);
        let tools = served(&transport, true).await;
        let outcome = tool(&tools, name).execute(context(), arguments).await;
        if let Err(error) = outcome {
            assert_ne!(error.code, TARGET_NOT_ALLOWED, "{name}");
        }
        // The project of each work item was read, from the organization.
        assert!(
            transport.requests().iter().any(|request| {
                request.path == format!("/contoso/_apis/wit/workitems/{IN_LIST}")
                    && request.query_value("fields") == Some("System.TeamProject")
            }),
            "{name} did not read the project of its work item"
        );
    }
    let transport = FixtureTransport::new(provider);
    let tools = served(&transport, true).await;
    tool(&tools, "delete_work_item")
        .execute(context(), json!({"id":IN_LIST}))
        .await
        .expect("an allowed work item is deleted");
    assert!(
        transport
            .requests()
            .iter()
            .any(|request| request.method == Method::DELETE)
    );
}

#[tokio::test]
async fn a_work_item_of_another_project_is_refused_at_either_end_before_anything_is_sent() {
    for (lead, follow) in [(OUTSIDE, IN_LIST), (IN_LIST, OUTSIDE)] {
        for (name, arguments) in calls(lead, follow) {
            if lead == IN_LIST && !TWO_ITEM_TOOLS.contains(&name) {
                continue;
            }
            let transport = FixtureTransport::new(provider);
            let tools = served(&transport, true).await;
            let error = refusal_of(&tools, name, arguments).await;
            assert_eq!(error.code, TARGET_NOT_ALLOWED, "{name} {lead} {follow}");
            assert!(
                only_project_reads(&transport),
                "{name} {lead} {follow} sent more than a read of a project"
            );
            // The refusal does not say where the work item is.
            assert!(!error.message.contains(OTHER), "{name}: {}", error.message);
            assert!(!error.message.contains("title"), "{name}");
        }
    }
}

#[tokio::test]
async fn the_refusal_is_the_one_of_a_project_that_is_not_on_the_list() {
    let transport = FixtureTransport::new(provider);
    let tools = served(&transport, true).await;
    let by_item = refusal_of(&tools, "get_work_item", json!({"id":OUTSIDE})).await;
    let by_project = refusal_of(
        &tools,
        "get_work_item",
        json!({"id":IN_LIST,"project":OTHER}),
    )
    .await;
    assert_eq!(by_item.code, by_project.code);
    assert_eq!(by_item.category, by_project.category);
    assert!(
        by_item.message.ends_with(REFUSAL_TAIL),
        "{}",
        by_item.message
    );
    assert!(by_project.message.ends_with(REFUSAL_TAIL));
}

#[tokio::test]
async fn a_project_that_cannot_be_read_is_refused_and_nothing_is_changed() {
    for unreadable in [NOT_FOUND, NO_PROJECT] {
        let transport = FixtureTransport::new(provider);
        let tools = served(&transport, true).await;
        for (name, arguments) in calls(unreadable, IN_LIST) {
            let error = refusal_of(&tools, name, arguments).await;
            assert_eq!(error.code, TARGET_NOT_ALLOWED, "{name} {unreadable}");
            assert!(!error.message.contains(OTHER));
        }
        assert!(only_project_reads(&transport), "{unreadable}");
    }
}

#[tokio::test]
async fn without_a_list_a_call_by_work_item_id_is_what_it_was() {
    let transport = FixtureTransport::new(provider);
    let tools = served(&transport, false).await;
    tool(&tools, "get_work_item")
        .execute(context(), json!({"id":OUTSIDE}))
        .await
        .expect("no list, no check");
    let requests = transport.requests();
    assert_eq!(requests.len(), 1);
    assert_eq!(
        requests[0].path,
        format!("/contoso/{OWN}/_apis/wit/workitems/{OUTSIDE}")
    );
}

#[tokio::test]
async fn wiql_returns_only_the_work_items_of_allowed_projects() {
    let transport = FixtureTransport::new(provider);
    let tools = served(&transport, true).await;
    let query = format!("SELECT [System.Id] FROM WorkItems WHERE [System.TeamProject] = '{OTHER}'");
    let found = tool(&tools, "search_work_items")
        .execute(context(), json!({"query":query}))
        .await
        .expect("the search runs");
    let ids: Vec<u64> = found
        .as_array()
        .expect("a list")
        .iter()
        .filter_map(|item| item["id"].as_u64())
        .collect();
    // The query named another project; its work item, and the one that does
    // not say its project, are not returned.
    assert_eq!(ids, [IN_LIST, ALSO_IN_LIST]);
    assert!(!found.to_string().contains(OTHER));
    assert!(found[0].get("System.TeamProject").is_none());

    // The project is read with the fields asked for, and not returned.
    let transport = FixtureTransport::new(provider);
    let tools = served(&transport, true).await;
    let asked = tool(&tools, "search_work_items")
        .execute(context(), json!({"query":query,"fields":["System.Title"]}))
        .await
        .expect("the search runs");
    assert!(asked[0].get("System.TeamProject").is_none());
    assert!(
        transport
            .requests()
            .iter()
            .any(|request| request.query_value("fields") == Some("System.Title,System.TeamProject"))
    );
}

#[tokio::test]
async fn wiql_that_matches_only_other_projects_finds_nothing_and_counts_nothing() {
    let transport = FixtureTransport::new(|request, _| {
        if request.path.ends_with("/_apis/wit/wiql") {
            return ok(json!({"workItems":[{"id":OUTSIDE}]}));
        }
        provider(request, 0)
    });
    let tools = served(&transport, true).await;
    let found = tool(&tools, "search_work_items")
        .execute(
            context(),
            json!({"query":"SELECT [System.Id] FROM WorkItems"}),
        )
        .await
        .expect("the search runs");
    assert_eq!(found, json!("No work items found."));

    // Too many matches: the answer does not give the count, which would
    // include the work items of projects that are not on the list.
    let many: Vec<Value> = (1..=250).map(|id| json!({"id":id})).collect();
    let transport = FixtureTransport::new(move |_, _| ok(json!({"workItems":many})));
    let tools = served(&transport, true).await;
    let found = tool(&tools, "search_work_items")
        .execute(
            context(),
            json!({"query":"SELECT [System.Id] FROM WorkItems"}),
        )
        .await
        .expect("the search runs");
    let text = found.as_str().expect("a sentence");
    assert!(text.contains("more work items than the 200"), "{text}");
    assert!(!text.contains("250"), "{text}");
}

#[tokio::test]
async fn the_text_search_returns_only_results_of_allowed_projects() {
    let hit = |id: &str, project: &str| {
        json!({
            "project":{"name":project},
            "fields":{"system.id":id,"system.title":"t","system.workitemtype":"Bug","system.state":"New"},
            "hits":[]
        })
    };
    let transport = FixtureTransport::new(move |_, _| {
        ok(json!({"count":2,"results":[hit("1",OWN),hit("2",OTHER)],"infoCode":0}))
    });
    let tools = served(&transport, true).await;
    let found = tool(&tools, "search_work_items_by_text")
        .execute(context(), json!({"query":"login"}))
        .await
        .expect("the search runs");
    assert_eq!(found["returned"], json!(1));
    assert_eq!(found["results"][0]["id"], json!(1));
    assert!(!found.to_string().contains(OTHER));
}

#[tokio::test]
async fn a_create_or_an_update_cannot_move_a_work_item_into_another_project() {
    let transport = silent();
    let tools = served(&transport, true).await;
    let outside = [
        r#"{"fields":{"System.AreaPath":"Secret Project\\Team"}}"#,
        r#"{"fields":{"system.teamproject":"Secret Project"}}"#,
        r#"{"fields":{"System.IterationPath":"Secret Project\\Sprint 1"}}"#,
        r#"{"fields":{"System.AreaPath":7}}"#,
        r#"{"fields":{"System.AreaId":7}}"#,
        r#"{"fields":{"System.IterationId":7}}"#,
    ];
    for document in outside {
        let error = refusal_of(
            &tools,
            "create_work_item",
            json!({"work_item_json":document}),
        )
        .await;
        assert_eq!(error.code, TARGET_NOT_ALLOWED, "{document}");
        let error = refusal_of(
            &tools,
            "update_work_item",
            json!({"id":IN_LIST,"work_item_json":document}),
        )
        .await;
        assert_eq!(error.code, TARGET_NOT_ALLOWED, "{document}");
    }
    // The silent provider panicked on any request: none was sent.

    let transport = FixtureTransport::new(provider);
    let tools = served(&transport, true).await;
    let inside = r#"{"fields":{"System.AreaPath":"Fabrikam Fiber\\Team","System.Title":"t"}}"#;
    let outcome = tool(&tools, "create_work_item")
        .execute(context(), json!({"work_item_json":inside}))
        .await;
    assert!(outcome.is_ok(), "{outcome:?}");
}

#[test]
fn the_scope_of_a_list_is_kept_and_a_list_that_cannot_be_read_is_not_a_toolkit() {
    let listed = AdoBoardsToolkitConfig::parse(&settings(&json!({"allowed_targets":[OWN]})))
        .expect("a list");
    assert!(listed.scope().is_some());
    for open in [json!({}), json!({"allowed_targets":[]})] {
        let bare = AdoBoardsToolkitConfig::parse(&settings(&open)).expect("no list");
        assert!(bare.scope().is_none(), "{open}");
    }
    assert!(
        AdoBoardsToolkitConfig::parse(&settings(&json!({"allowed_targets":"Fabrikam"}))).is_err()
    );
}
