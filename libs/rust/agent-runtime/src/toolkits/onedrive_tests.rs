//! The `OneDrive` tools (#5065) against a fake Graph. The work on a drive is
//! the one of the `SharePoint` tools and has its tests there; this suite holds
//! what is the person's own drive, the files that others share, and the
//! toolkit around them.

use std::collections::BTreeSet;
use std::sync::Arc;

use adk_core::{AdkError, ErrorCategory};
use adk_tool::BasicToolset;
use reqwest::Method;
use serde_json::{Map, Value, json};

use super::families::microsoft_delegated::config::DelegatedToolkitConfig;
use super::families::microsoft_drive::wire::DriveErrorCode;
use super::families::office_host::SharedOfficeToolHost;
use super::families::onedrive::catalogue::onedrive_type_entry;
use super::families::onedrive::tools::{served_tool_names, test_build, tool_catalog};
use super::microsoft_mock::{TOKEN, policy, run, settings, tokens, tools};
use super::sharepoint_content_tests::{FakeGraph, FakeHost, Reply, UNKNOWN};
use super::toolkit_access::{AccessScope, always_asks};
use crate::tool_category::canonical_key;

const FIELD: &str = "outlook_configuration";
const ME: &str = "graph.microsoft.com/v1.0/me/drive";
const DRIVE: &str = "graph.microsoft.com/v1.0/drives/own";
const THEIRS: &str = "graph.microsoft.com/v1.0/drives/theirs/items/s1";
const SEARCH: &str = "graph.microsoft.com/v1.0/search/query";
const CHANGES: [&str; 5] = [
    "upload_file",
    "create_folder",
    "move_file",
    "copy_file",
    "delete_file",
];

fn toolset(graph: &Arc<FakeGraph>, host: Option<&SharedOfficeToolHost>) -> BasicToolset {
    let names = served_tool_names();
    let names: Vec<&str> = names.iter().map(String::as_str).collect();
    // The mailbox of the credential is not for files: it changes nothing.
    let settings = settings(FIELD, &names, Some("shared@example.test"));
    let config = DelegatedToolkitConfig::parse("onedrive", "files", FIELD, &settings, &tokens())
        .expect("a configuration");
    test_build(config, &policy(), host, graph.clone())
        .expect("a toolset")
        .toolset
}

async fn call(graph: &Arc<FakeGraph>, tool: &str, arguments: Value) -> Result<Value, AdkError> {
    let host = FakeHost::new().shared();
    run(&toolset(graph, Some(&host)), tool, arguments).await
}

fn item(drive: &str, id: &str, name: &str, facet: &Value) -> Value {
    let mut item = json!({
        "id": id, "name": name, "size": 5, "eTag": format!("\"{id},1\""),
        "webUrl": format!("https://tenant-my.sharepoint.com/{id}"),
        "parentReference": {"driveId": drive, "path": format!("/drives/{drive}/root:")},
    });
    for (key, value) in facet.as_object().expect("a facet") {
        item[key] = value.clone();
    }
    item
}

fn file(drive: &str, id: &str, name: &str) -> Value {
    item(
        drive,
        id,
        name,
        &json!({"file": {"mimeType": "text/plain"}}),
    )
}

fn folder(drive: &str, id: &str, name: &str) -> Value {
    item(drive, id, name, &json!({"folder": {"childCount": 2}}))
}

/// The person's drive with the folder `Reports` and the file `a.txt`.
fn own_drive() -> Arc<FakeGraph> {
    let graph = FakeGraph::new();
    let mut root = folder("own", "root-id", "root");
    root["root"] = json!({});
    for (path, answer) in [
        (
            ME.to_owned(),
            json!({"id": "own", "webUrl": "https://tenant-my.sharepoint.com/personal/me/Documents"}),
        ),
        (format!("{DRIVE}/root"), root),
        (
            format!("{DRIVE}/root:/Reports"),
            folder("own", "d1", "Reports"),
        ),
        (format!("{DRIVE}/root:/a.txt"), file("own", "f1", "a.txt")),
        (THEIRS.to_owned(), file("theirs", "s1", "plan.txt")),
    ] {
        graph.on(Method::GET, &path, vec![Reply::json(200, &answer)]);
    }
    graph
}

/// Every request that can change something, but the search, which is a POST.
fn sent(graph: &FakeGraph) -> usize {
    graph
        .requests()
        .iter()
        .filter(|(method, path)| method != Method::GET && path != SEARCH)
        .count()
}

fn hit(resource: &Value) -> Value {
    json!({"hitId": resource["id"], "rank": 1, "resource": resource})
}

fn hits(found: &[Value], more: bool) -> Reply {
    Reply::json(
        200,
        &json!({"value": [{"hitsContainers": [{
            "hits": found, "total": found.len(), "moreResultsAvailable": more,
        }]}]}),
    )
}

// -- the toolkit ------------------------------------------------------------

#[tokio::test]
async fn the_tools_the_catalogue_and_the_access_contract_agree() {
    let entry = onedrive_type_entry();
    let read_only = AccessScope::of("onedrive", &Map::new())
        .expect("rules")
        .expect("a scope");
    let asks = always_asks("onedrive").expect("a list");
    let host = FakeHost::new().shared();
    let served = tools(&toolset(&FakeGraph::new(), Some(&host))).await;
    assert_eq!(served.len(), 11);
    for tool in &served {
        let name = tool.name();
        assert_eq!(
            tool.parameters_schema().as_ref(),
            entry["args_schemas"].get(name),
            "{name}"
        );
        let changes = CHANGES.contains(&name);
        assert_eq!(read_only.withholds(name), changes, "{name}");
        let key = canonical_key(name).expect("a key");
        // Saving a file changes the project's files, not the drive.
        let writes = changes || name == "save_file_to_artifacts";
        assert_eq!(tool.is_read_only(), !writes, "{name}");
        assert_eq!(asks.contains(key.as_str()), name == "delete_file", "{name}");
    }
    let properties = &entry["settings"]["properties"];
    assert_eq!(
        properties["selected_tools"]["items"]["enum"],
        json!(served_tool_names())
    );
    assert_eq!(properties["access"]["default"], "read_only");
}

#[tokio::test]
async fn a_run_without_a_file_store_has_no_tool_that_needs_one() {
    let offered: BTreeSet<String> = tools(&toolset(&FakeGraph::new(), None))
        .await
        .iter()
        .map(|tool| tool.name().to_owned())
        .collect();
    let expected: BTreeSet<String> = tool_catalog()
        .into_iter()
        .filter(|(_, needs_host)| !needs_host)
        .map(|(name, _)| name.to_owned())
        .collect();
    assert_eq!(offered, expected);
    assert_eq!(expected.len(), 8);
}

// -- the person's own drive -------------------------------------------------

#[tokio::test]
async fn the_top_of_the_drive_is_listed_with_paths_the_other_tools_take() {
    let graph = own_drive();
    let shortcut = json!({
        "id": "x1", "name": "Team plans", "parentReference": {"driveId": "own"},
        "remoteItem": folder("theirs", "s2", "Plans"),
    });
    graph.on(
        Method::GET,
        &format!("{DRIVE}/items/root-id/children"),
        vec![Reply::json(
            200,
            &json!({"value": [folder("own", "d1", "Reports"), file("own", "f1", "a.txt"), shortcut]}),
        )],
    );
    let answer = call(&graph, "list_files", json!({})).await.expect("a list");
    assert_eq!(answer["folder"], "/");
    assert_eq!(answer["more"], false);
    let paths: Vec<&Value> = answer["entries"]
        .as_array()
        .expect("entries")
        .iter()
        .map(|entry| &entry["path"])
        .collect();
    assert_eq!(paths, ["Reports", "a.txt", "shared:/theirs/s2"]);
    assert_eq!(answer["entries"][2]["name"], "Team plans");
    let request = graph.only(&Method::GET, ME);
    assert!(request.url.query().expect("a query").contains("webUrl"));
    assert_eq!(
        request.headers["authorization"].to_str().expect("a header"),
        format!("Bearer {TOKEN}")
    );
}

#[tokio::test]
async fn a_file_is_not_listed_and_a_missing_folder_is_named() {
    let graph = own_drive();
    graph.on(
        Method::GET,
        &format!("{DRIVE}/root:/Old"),
        vec![Reply::status(404)],
    );
    let error = call(&graph, "list_files", json!({"folder": "a.txt"}))
        .await
        .expect_err("a file");
    assert!(error.message.contains("is not a folder"), "{error}");
    let error = call(&graph, "list_files", json!({"folder": "Old"}))
        .await
        .expect_err("nothing there");
    assert_eq!(error.category, ErrorCategory::NotFound);
}

#[tokio::test]
async fn a_person_without_a_onedrive_is_told_so() {
    let graph = FakeGraph::new();
    graph.on(Method::GET, ME, vec![Reply::status(404)]);
    let error = call(&graph, "list_files", json!({}))
        .await
        .expect_err("no drive");
    assert!(error.message.contains("no OneDrive"), "{error}");
}

#[tokio::test]
async fn a_file_is_read_as_text_and_a_part_of_it_by_lines() {
    let graph = own_drive();
    graph.on(
        Method::GET,
        &format!("{DRIVE}/items/f1/content"),
        vec![Reply::bytes(b"one\ntwo\nthree\n")],
    );
    let all = call(&graph, "read_file", json!({"path": "a.txt"}))
        .await
        .expect("the text");
    assert_eq!(all, "one\ntwo\nthree\n");
    let part = json!({"path": "a.txt", "start_line": 2, "end_line": 2});
    let part = call(&graph, "read_file", part).await.expect("a line");
    assert!(part.as_str().expect("text").starts_with("two"), "{part}");
}

/// The checks come before the download: no route for the content exists.
#[tokio::test]
async fn a_file_that_cannot_be_read_is_refused_before_the_download() {
    for (name, size, cause) in [
        ("tool.exe", 5, "Not supported"),
        ("photo.png", 5, "not supported"),
        ("big.txt", 21 * 1_024 * 1_024, "20 MB"),
    ] {
        let graph = own_drive();
        let mut found = file("own", "f9", name);
        found["size"] = json!(size);
        graph.on(
            Method::GET,
            &format!("{DRIVE}/root:/{name}"),
            vec![Reply::json(200, &found)],
        );
        let error = call(&graph, "read_file", json!({"path": name}))
            .await
            .expect_err(name);
        assert!(error.message.contains(cause), "{name}: {error}");
    }
}

#[tokio::test]
async fn a_text_becomes_a_file_and_never_replaces_one_unasked() {
    let graph = own_drive();
    graph.on(
        Method::GET,
        &format!("{DRIVE}/root:/Reports/new.txt"),
        vec![Reply::status(404)],
    );
    let content = format!("{DRIVE}/root:/Reports/new.txt:/content");
    graph.on(
        Method::PUT,
        &content,
        vec![Reply::json(201, &file("own", "n1", "new.txt"))],
    );
    let arguments = json!({"folder": "Reports", "filename": "new.txt", "content": "hello"});
    let answer = call(&graph, "upload_file", arguments)
        .await
        .expect("an upload");
    assert_eq!(answer["path"], "Reports/new.txt");
    let put = graph.only(&Method::PUT, &content);
    assert_eq!(put.body, b"hello");
    assert!(put.url.query().expect("a query").contains("fail"));

    let taken = json!({"filename": "a.txt", "content": "hello"});
    let error = call(&graph, "upload_file", taken)
        .await
        .expect_err("a taken name");
    assert!(error.message.contains("exists already"), "{error}");
    assert_eq!(sent(&graph), 1);
}

#[tokio::test]
async fn a_file_of_the_project_is_uploaded_and_replaces_when_asked() {
    let graph = own_drive();
    let content = format!("{DRIVE}/root:/a.txt:/content");
    graph.on(
        Method::PUT,
        &content,
        vec![Reply::json(200, &file("own", "f1", "a.txt"))],
    );
    let host = FakeHost::new();
    host.with_object("docs", "a.txt", b"new text");
    let toolset = toolset(&graph, Some(&host.shared()));
    let arguments = json!({"filepath": "/docs/a.txt", "replace": true});
    let answer = run(&toolset, "upload_file", arguments)
        .await
        .expect("an upload");
    assert_eq!(answer["replaced"], true);
    let put = graph.only(&Method::PUT, &content);
    assert_eq!(put.body, b"new text");
    assert!(put.url.query().expect("a query").contains("replace"));
    for arguments in [
        json!({"filepath": "/docs/a.txt", "content": "x", "filename": "a.txt"}),
        json!({"content": "x"}),
        json!({}),
    ] {
        let error = run(&toolset, "upload_file", arguments)
            .await
            .expect_err("an incomplete call");
        assert_eq!(error.category, ErrorCategory::InvalidInput);
    }
    assert_eq!(sent(&graph), 1);
}

/// The approval names the folder and its size; the top cannot be deleted.
#[tokio::test]
async fn a_deletion_is_checked_and_sent_once() {
    let graph = own_drive();
    let address = format!("{DRIVE}/items/d1");
    graph.on(Method::DELETE, &address, vec![Reply::status(503)]);
    let wrong = json!({"path": "Reports", "is_folder": true, "direct_children": 1});
    call(&graph, "delete_file", wrong)
        .await
        .expect_err("a wrong count");
    let top = json!({"path": "/", "is_folder": true, "direct_children": 2});
    let error = call(&graph, "delete_file", top).await.expect_err("the top");
    assert!(error.message.contains("the top of the OneDrive"), "{error}");
    assert_eq!(sent(&graph), 0);
    let right = json!({"path": "Reports", "is_folder": true, "direct_children": 2});
    let error = call(&graph, "delete_file", right)
        .await
        .expect_err("a server failure");
    assert!(error.message.contains(UNKNOWN), "{error}");
    assert!(!error.message.contains("SharePoint"), "{error}");
    assert_eq!(graph.count(&Method::DELETE, &address), 1);
}

/// Bytes come only from the hosts of the person's organization, and the token
/// goes to none of them.
#[tokio::test]
async fn a_download_is_fetched_only_from_the_own_organization() {
    let content = format!("{THEIRS}/content");
    for host in ["tenant.sharepoint.com", "tenant-my.sharepoint.com"] {
        let graph = own_drive();
        graph.on(
            Method::GET,
            &content,
            vec![Reply::redirect(&format!("https://{host}/d?t=1"))],
        );
        let address = format!("{host}/d");
        graph.on(Method::GET, &address, vec![Reply::bytes(b"their plan")]);
        let text = call(&graph, "read_file", json!({"path": "shared:/theirs/s1"}))
            .await
            .expect(host);
        assert_eq!(text, "their plan");
        let download = graph.only(&Method::GET, &address);
        assert!(!download.headers.contains_key("authorization"));
    }
    for (address, cause) in [
        ("https://other-my.sharepoint.com/d", "another organization"),
        ("https://tenantx.sharepoint.com/d", "another organization"),
        ("https://tenant.sharepoint.com.evil.test/d", "invalid"),
        ("http://tenant-my.sharepoint.com/d", "invalid"),
    ] {
        let graph = own_drive();
        graph.on(Method::GET, &content, vec![Reply::redirect(address)]);
        let error = call(&graph, "read_file", json!({"path": "shared:/theirs/s1"}))
            .await
            .expect_err(address);
        assert!(error.message.contains(cause), "{address}: {error}");
        assert!(
            graph
                .requests()
                .iter()
                .all(|(_, path)| path.starts_with("graph.microsoft.com/")),
            "{address}"
        );
    }
}

// -- what other people share ------------------------------------------------

#[tokio::test]
async fn shared_files_are_found_and_the_persons_own_are_left_out() {
    let graph = own_drive();
    let mut no_id = file("theirs", "s3", "b.txt");
    no_id.as_object_mut().expect("an item").remove("id");
    let mut bare = hit(&no_id);
    bare["hitId"] = json!("s3");
    let found = [
        hit(&file("own", "f1", "a.txt")),
        hit(&file("theirs", "s1", "plan.txt")),
        bare,
    ];
    graph.on(Method::POST, SEARCH, vec![hits(&found, false)]);
    let arguments = json!({"query": "plan\" OR path:\"x"});
    let answer = call(&graph, "search_shared_files", arguments)
        .await
        .expect("results");
    let results = answer["results"].as_array().expect("results");
    let paths: Vec<&Value> = results.iter().map(|found| &found["path"]).collect();
    assert_eq!(paths, ["shared:/theirs/s1", "shared:/theirs/s3"]);
    assert_eq!(results[0]["name"], "plan.txt");
    assert_eq!(answer["more"], false);
    // The words are quoted, so none of them is an operator.
    let body: Value =
        serde_json::from_slice(&graph.only(&Method::POST, SEARCH).body).expect("a body");
    assert_eq!(
        body["requests"][0]["query"]["queryString"],
        "(\"plan\" \"OR\" \"path\" \"x\") AND isDocument=true"
    );
    let error = call(&graph, "search_shared_files", json!({"query": "\"*\""}))
        .await
        .expect_err("no word");
    assert_eq!(error.category, ErrorCategory::InvalidInput);
}

#[tokio::test]
async fn a_shared_file_is_read_and_saved() {
    let graph = own_drive();
    graph.on(
        Method::GET,
        &format!("{THEIRS}/content"),
        vec![Reply::bytes(b"their plan")],
    );
    let host = FakeHost::new();
    let toolset = toolset(&graph, Some(&host.shared()));
    let path = json!({"path": "shared:/theirs/s1"});
    let text = run(&toolset, "read_file", path.clone())
        .await
        .expect("the text");
    assert_eq!(text, "their plan");
    let info = run(&toolset, "get_file_info", path).await.expect("facts");
    assert_eq!(info["name"], "plan.txt");
    let save = json!({"path": "shared:/theirs/s1", "bucket": "docs"});
    run(&toolset, "save_file_to_artifacts", save)
        .await
        .expect("a saved file");
    assert_eq!(
        host.object("docs", "plan.txt").as_deref(),
        Some(&b"their plan"[..])
    );
}

#[tokio::test]
async fn a_shared_file_is_never_changed() {
    let shared = "shared:/theirs/s1";
    for (tool, arguments) in [
        (
            "delete_file",
            json!({"path": shared, "is_folder": false, "direct_children": 0}),
        ),
        ("move_file", json!({"path": shared, "new_name": "b.txt"})),
        (
            "move_file",
            json!({"path": "a.txt", "destination_folder": shared}),
        ),
        (
            "copy_file",
            json!({"path": shared, "destination_folder": "/"}),
        ),
        (
            "copy_file",
            json!({"path": "a.txt", "destination_folder": shared}),
        ),
        ("create_folder", json!({"path": "shared:/theirs/new"})),
        (
            "upload_file",
            json!({"folder": shared, "filename": "b.txt", "content": "x"}),
        ),
    ] {
        let graph = own_drive();
        let error = call(&graph, tool, arguments).await.expect_err(tool);
        assert!(
            error.message.contains("shared from another drive"),
            "{tool}: {error}"
        );
        assert_eq!(sent(&graph), 0, "{tool}");
    }
}

#[tokio::test]
async fn a_shared_path_is_only_the_one_a_search_gave() {
    for path in [
        "shared:/",
        "shared:/theirs",
        "shared:/theirs/",
        "shared:/a/b/c",
    ] {
        let graph = own_drive();
        let error = call(&graph, "get_file_info", json!({"path": path}))
            .await
            .expect_err(path);
        assert_eq!(error.category, ErrorCategory::InvalidInput, "{path}");
        assert!(graph.requests().is_empty(), "{path}");
    }
    let graph = own_drive();
    for path in ["../a.txt", "Reports/../../x", "x%2f..%2fa.txt"] {
        call(&graph, "get_file_info", json!({"path": path}))
            .await
            .expect_err(path);
    }
}

// -- the failures -----------------------------------------------------------

#[tokio::test]
async fn a_refusal_names_the_permission_that_the_call_needs() {
    let children = format!("{DRIVE}/items/root-id/children");
    for (tool, arguments, needed) in [
        ("list_files", json!({}), "permission Files.Read:"),
        (
            "create_folder",
            json!({"path": "New"}),
            "permission Files.ReadWrite:",
        ),
        (
            "search_shared_files",
            json!({"query": "plan"}),
            "permission Files.Read.All:",
        ),
        (
            "get_file_info",
            json!({"path": "shared:/other/s9"}),
            "permission Files.Read.All:",
        ),
    ] {
        let graph = own_drive();
        for (method, address, status) in [
            (Method::GET, children.as_str(), 403),
            (Method::GET, &format!("{DRIVE}/root:/New"), 404),
            (Method::POST, children.as_str(), 403),
            (Method::POST, SEARCH, 403),
            (
                Method::GET,
                "graph.microsoft.com/v1.0/drives/other/items/s9",
                403,
            ),
        ] {
            graph.on(method, address, vec![Reply::status(status)]);
        }
        let error = call(&graph, tool, arguments).await.expect_err(tool);
        assert!(error.message.contains(needed), "{tool}: {error}");
        assert!(!error.message.contains("SharePoint"), "{tool}: {error}");
    }
}

/// A rejected token asks for the sign-in, as the other Microsoft toolkits do.
#[tokio::test]
async fn a_rejected_token_asks_for_the_sign_in() {
    let graph = FakeGraph::new();
    graph.on(Method::GET, ME, vec![Reply::status(401)]);
    let error = call(&graph, "list_files", json!({}))
        .await
        .expect_err("a rejected token");
    assert!(super::delegated_auth::delegated_authorization_requirement(&error).is_some());
    // A failure of the network is not one of the token.
    let graph = FakeGraph::new();
    graph.on(Method::GET, ME, vec![Reply::Fail(DriveErrorCode::Timeout)]);
    let error = call(&graph, "list_files", json!({}))
        .await
        .expect_err("a timeout");
    assert_eq!(error.category, ErrorCategory::Timeout);
}
