//! `search_code` and `search_work_items_by_text` over the Azure DevOps Search
//! service (#2282): the request they send, the window they answer, and the
//! sentence a refused address leaves the model.

use std::sync::Arc;

use reqwest::{Method, StatusCode};
use serde_json::{Value, json};

use super::ado_test_support::{
    FixtureTransport, TOKEN, client, context, ok, policy, settings, status, text, tool, tools,
};
use super::families::ado::client::{AdoClientError, AdoClientErrorCode};
use super::families::ado_boards::client::AdoBoardsClient;
use super::families::ado_boards::search::SearchByText;
use super::families::ado_repos::client::AdoReposClient;
use super::families::ado_repos::config::AdoReposToolkitConfig;
use super::families::ado_repos::search::{SearchCode, build_snippets};
use super::families::ado_repos::tools::build_with_client;

const SEARCH_HOST: &str = "almsearch.dev.azure.com";

fn boards(transport: Arc<FixtureTransport>) -> AdoBoardsClient {
    let (ado, family) = client(&json!({}), transport);
    AdoBoardsClient::with_client(ado, family.limit)
}

fn repos(transport: Arc<FixtureTransport>) -> AdoReposClient {
    let config = AdoReposToolkitConfig::parse(&settings(&json!({
        "repository_id":"web","base_branch":"main","active_branch":null
    })))
    .expect("repos configuration");
    let (connection, repository) = config.into_parts();
    AdoReposClient::with_client(
        super::families::ado::client::AdoClient::with_transport(connection, transport),
        repository,
    )
}

fn text_query(query: &str) -> SearchByText<'_> {
    SearchByText {
        query,
        work_item_type: None,
        state: None,
        assigned_to: None,
        area_path: None,
        top: None,
        skip: None,
        include_highlights: false,
    }
}

fn code_query(query: &str) -> SearchCode<'_> {
    SearchCode {
        query,
        branch: None,
        path: None,
        top: None,
        skip: None,
        include_snippets: true,
    }
}

fn work_item_hit(id: &str, title: &str) -> Value {
    json!({
        "project":{"name":"Fabrikam Fiber","id":"p1"},
        "fields":{
            "system.id":id,"system.title":title,"system.workitemtype":"Bug",
            "system.state":"Active","system.assignedto":"Ada <ada@contoso.com>"
        },
        "hits":[
            {"fieldReferenceName":"System.Title","highlights":["Fix <highlighthit>login</highlighthit> crash"]},
            {"fieldReferenceName":"System.Title","highlights":["Fix <highlighthit>login</highlighthit> crash"]},
            {"fieldReferenceName":"System.Description","highlights":["the <highlighthit>login</highlighthit> form"]}
        ],
        "url":"https://almsearch.dev.azure.com/contoso/_apis/wit/workItems/1"
    })
}

#[tokio::test]
async fn a_text_search_goes_to_the_search_address_with_the_project_and_filters() {
    let transport = FixtureTransport::new(|_, _| {
        ok(json!({"count":1,"results":[work_item_hit("42","Login fails")],"infoCode":0}))
    });
    let mut request = text_query("login");
    request.state = Some(vec!["Active".to_owned()]);
    request.include_highlights = true;
    let result = boards(transport.clone())
        .search_work_items_by_text(&request)
        .await
        .expect("search");

    let sent = transport.requests();
    assert_eq!(sent.len(), 1);
    assert_eq!(sent[0].method, Method::POST);
    assert_eq!(sent[0].host, SEARCH_HOST);
    assert_eq!(
        sent[0].path,
        "/contoso/Fabrikam Fiber/_apis/search/workitemsearchresults"
    );
    assert_eq!(sent[0].query_value("api-version"), Some("7.1"));
    assert_eq!(
        sent[0].body,
        Some(json!({
            "searchText":"login",
            "filters":{"System.TeamProject":["Fabrikam Fiber"],"System.State":["Active"]},
            "$top":5,"$skip":0
        }))
    );
    assert_eq!(result["total_count"], json!(1));
    assert_eq!(result["truncated"], json!(false));
    let first = &result["results"][0];
    assert_eq!(first["id"], json!(42));
    assert_eq!(
        first["url"],
        json!("https://dev.azure.com/contoso/_workitems/edit/42")
    );
    assert_eq!(first["assigned_to"], json!("Ada <ada@contoso.com>"));
    // The markup is gone and the repeated fragment is told once.
    assert_eq!(
        first["highlights"],
        json!([
            {"field":"System.Title","text":"Fix login crash"},
            {"field":"System.Description","text":"the login form"}
        ])
    );
    assert!(result.get("next_skip").is_none());
}

#[tokio::test]
async fn a_cut_window_offers_the_next_skip_and_the_ceiling_stops_it() {
    let transport = FixtureTransport::new(|request, _| {
        let skip = request
            .body
            .as_ref()
            .and_then(|body| body["$skip"].as_u64());
        let results: Vec<Value> = (0..5)
            .map(|index| work_item_hit(&index.to_string(), "Login fails"))
            .collect();
        ok(json!({"count":2000,"results":results,"skip":skip}))
    });
    let client = boards(transport.clone());
    let mut request = text_query("login");
    let first = client
        .search_work_items_by_text(&request)
        .await
        .expect("first window");
    assert_eq!(first["truncated"], json!(true));
    assert_eq!(first["next_skip"], json!(5));

    request.skip = Some(996);
    let last = client
        .search_work_items_by_text(&request)
        .await
        .expect("ceiling window");
    assert!(last.get("next_skip").is_none(), "{last}");
    assert!(
        last["warnings"][0]
            .as_str()
            .expect("warning")
            .contains("paging limit of 1000")
    );
}

#[tokio::test]
async fn a_window_the_token_cannot_read_strides_over_and_an_empty_one_explains_itself() {
    let transport =
        FixtureTransport::new(|_, _| ok(json!({"count":300,"results":[],"infoCode":11})));
    let result = boards(transport)
        .search_work_items_by_text(&text_query("login"))
        .await
        .expect("search");
    assert_eq!(result["returned"], json!(0));
    assert_eq!(result["next_skip"], json!(50));
    let warnings = result["warnings"].to_string();
    assert!(
        warnings.contains("not readable with the current token"),
        "{warnings}"
    );
    assert!(warnings.contains("No matches in this window"), "{warnings}");
}

#[tokio::test]
async fn highlights_are_kept_to_the_first_five_results() {
    let transport = FixtureTransport::new(|_, _| {
        let results: Vec<Value> = (0..7)
            .map(|index| work_item_hit(&index.to_string(), "Login fails"))
            .collect();
        ok(json!({"count":7,"results":results}))
    });
    let mut request = text_query("login");
    request.top = Some(7);
    request.include_highlights = true;
    let result = boards(transport)
        .search_work_items_by_text(&request)
        .await
        .expect("search");
    let with: usize = result["results"]
        .as_array()
        .expect("results")
        .iter()
        .filter(|entry| entry.get("highlights").is_some())
        .count();
    assert_eq!(with, 5);
    assert!(
        result["warnings"]
            .to_string()
            .contains("first 5 result(s); 2 further")
    );
}

#[tokio::test]
async fn an_empty_query_is_refused_without_a_request() {
    let transport = FixtureTransport::new(|_, _| panic!("no request for an empty query"));
    let error = boards(transport.clone())
        .search_work_items_by_text(&text_query("  "))
        .await
        .expect_err("empty");
    assert_eq!(error.code(), AdoClientErrorCode::InvalidInput);
    assert!(repos(transport).search_code(&code_query("")).await.is_err());
}

fn code_transport() -> Arc<FixtureTransport> {
    FixtureTransport::new(|request, _| {
        if request.method == Method::GET && request.path.ends_with("/git/repositories/web") {
            return ok(json!({"id":"3f2c","name":"WebApp"}));
        }
        if request.method == Method::GET {
            assert_eq!(
                request.query_value("versionDescriptor.version"),
                Some("c0ffee")
            );
            assert_eq!(
                request.query_value("versionDescriptor.versionType"),
                Some("commit")
            );
            return text("line 1\nline 2\nfn queue_jobs_now() {}\nline 4\nline 5\nline 6\n");
        }
        ok(json!({
            "count":2,
            "results":[
                {"fileName":"jobs.rs","path":"/src/jobs.rs",
                 "project":{"name":"Fabrikam Fiber"},"repository":{"name":"WebApp"},
                 "matches":{"content":[{"charOffset":14,"length":14}]},
                 "versions":[{"branchName":"main","changeId":"c0ffee"}]},
                {"fileName":"queue.md","path":"/docs/queue.md",
                 "project":{"name":"Fabrikam Fiber"},"repository":{"name":"WebApp"},
                 "matches":{"fileName":[{"charOffset":0,"length":5}]},
                 "versions":[{"branchName":"main","changeId":"c0ffee"}]}
            ]
        }))
    })
}

#[tokio::test]
async fn a_code_search_filters_by_repository_name_and_reads_the_snippet() {
    let transport = code_transport();
    let mut request = code_query("queue_jobs_now");
    request.branch = Some("main");
    request.path = Some("/src");
    let result = repos(transport.clone())
        .search_code(&request)
        .await
        .expect("search");

    let sent = transport.requests();
    let search = sent
        .iter()
        .find(|request| request.method == Method::POST)
        .expect("the search request");
    assert_eq!(search.host, SEARCH_HOST);
    assert_eq!(
        search.path,
        "/contoso/Fabrikam Fiber/_apis/search/codesearchresults"
    );
    assert_eq!(
        search.body,
        Some(json!({
            "searchText":"queue_jobs_now",
            "filters":{
                "Project":["Fabrikam Fiber"],"Repository":["WebApp"],
                "Branch":["main"],"Path":["/src"]
            },
            "$top":5,"$skip":0,"includeSnippet":true
        }))
    );
    let first = &result["results"][0];
    assert_eq!(first["repository"], json!("WebApp"));
    assert_eq!(first["match_count"], json!(1));
    assert_eq!(first["branch"], json!("main"));
    assert_eq!(first["snippets"][0]["line"], json!(3));
    assert!(
        first["snippets"][0]["snippet"]
            .as_str()
            .expect("snippet")
            .contains("fn queue_jobs_now() {}")
    );
    // A file matched on its name alone says so and has no snippet.
    let second = &result["results"][1];
    assert_eq!(second["match_count"], json!(0));
    assert_eq!(second["matched_on"], json!(["fileName"]));
    assert!(second.get("snippets").is_none());
}

#[tokio::test]
async fn a_glob_path_travels_in_the_query_and_snippets_can_be_left_out() {
    let transport = code_transport();
    let mut request = code_query("queue_jobs_now");
    request.path = Some("/src/**/utils dir");
    request.include_snippets = false;
    let result = repos(transport.clone())
        .search_code(&request)
        .await
        .expect("search");
    let sent = transport.requests();
    assert!(
        sent.iter().all(|request| request.method != Method::GET
            || request.path.ends_with("/git/repositories/web")),
        "no file is read when snippets are off"
    );
    let search = sent
        .iter()
        .find(|request| request.method == Method::POST)
        .expect("search");
    let body = search.body.as_ref().expect("body");
    assert_eq!(
        body["searchText"],
        json!("(queue_jobs_now) path:\"src/**/utils dir\"")
    );
    assert!(body["filters"].get("Path").is_none());
    assert_eq!(body["includeSnippet"], json!(false));
    assert!(result["results"][0].get("snippets").is_none());
}

#[test]
fn snippets_are_cut_around_the_matched_lines() {
    let content = "a\nb\nc\nneedle one\ne\nf\ng\nh\ni\nneedle two\nk\n";
    let snippets = build_snippets(content, &[8, 9, 200, 33]);
    assert_eq!(snippets.len(), 2, "{snippets:?}");
    assert_eq!(snippets[0]["line"], json!(4));
    assert_eq!(snippets[0]["snippet"], json!("b\nc\nneedle one\ne\nf"));
    assert_eq!(snippets[1]["line"], json!(10));
}

#[tokio::test]
async fn a_refused_search_address_is_named_in_the_error() {
    let transport = FixtureTransport::new(|_, _| {
        Err(AdoClientError::fixture(
            AdoClientErrorCode::EgressRefused,
            false,
        ))
    });
    let error = boards(transport)
        .search_work_items_by_text(&text_query("login"))
        .await
        .expect_err("refused");
    assert_eq!(error.code(), AdoClientErrorCode::EgressRefused);
    let message = error.model_visible_message().expect("the sentence");
    assert!(message.contains(SEARCH_HOST), "{message}");
    assert!(message.contains("allowlist"), "{message}");
    assert!(!message.contains(TOKEN));
}

#[tokio::test]
async fn permission_and_missing_service_failures_keep_their_codes() {
    for (code, expected) in [
        (StatusCode::UNAUTHORIZED, AdoClientErrorCode::Authentication),
        (StatusCode::FORBIDDEN, AdoClientErrorCode::Authorization),
        (StatusCode::NOT_FOUND, AdoClientErrorCode::NotFound),
        (
            StatusCode::TOO_MANY_REQUESTS,
            AdoClientErrorCode::RateLimited,
        ),
    ] {
        let transport = FixtureTransport::new(move |_, _| status(code, None));
        let error = boards(transport)
            .search_work_items_by_text(&text_query("login"))
            .await
            .expect_err("failure");
        assert_eq!(error.code(), expected, "{code}");
    }
}

#[tokio::test]
async fn the_tools_are_served_read_only_and_reject_unknown_arguments() {
    let transport = code_transport();
    let toolset =
        build_with_client("repos", &[], &policy(&[]), Arc::new(repos(transport))).expect("toolset");
    let served = tools(&toolset).await;
    let search = tool(&served, "search_code");
    assert!(search.is_read_only());
    assert!(
        search
            .execute(context(), json!({"query":"x","bogus":1}))
            .await
            .is_err()
    );
    let answer = search
        .execute(context(), json!({"query":"queue_jobs_now","top":1}))
        .await
        .expect("answer");
    assert_eq!(answer["returned"], json!(2));
}
