//! The file tools of the `SharePoint` toolkit (#5064) against a fake Graph:
//! what each one sends, what it refuses before anything is sent, and what it
//! says when Graph refuses or does not confirm a change.

use reqwest::Method;
use reqwest::header::{AUTHORIZATION, IF_MATCH};
use serde_json::{Map, Value, json};

use super::delegated_auth::delegated_authorization_requirement;
use super::families::sharepoint::client::SharePointClientErrorCode;
use super::sharepoint_content_tests::{
    CONFLICT, FORBIDDEN, FakeGraph, FakeHost, RATE_LIMITED, Reply, UNKNOWN, client, err, ok,
    refused,
};
use super::toolkit_access::AccessScope;
use std::sync::Arc;

const DRIVE: &str = "graph.microsoft.com/v1.0/drives/drive-docs";
const OTHER: &str = "graph.microsoft.com/v1.0/drives/drive-priv";
const MONITOR: &str = "tenant.sharepoint.com/_api/v2.1/monitor/1";

/// An item as Graph answers it, in the library "Shared Documents".
fn item(id: &str, folder: &str, name: &str, facet: &Value) -> Value {
    let mut item = json!({
        "id": id, "name": name, "eTag": format!("\"{id},1\""), "size": 12,
        "webUrl": format!("https://tenant.sharepoint.com/teams/project/{id}"),
        "createdDateTime": "2026-01-02T03:04:05Z",
        "lastModifiedDateTime": "2026-02-03T04:05:06Z",
        "createdBy": {"user": {"displayName": "Ann"}},
        "lastModifiedBy": {"user": {"displayName": "Bo"}},
        "parentReference": {
            "driveId": "drive-docs",
            "path": format!("/drives/drive-docs/root:{folder}"),
        },
    });
    for (key, value) in facet.as_object().expect("a facet") {
        item[key] = value.clone();
    }
    item
}

fn file(id: &str, folder: &str, name: &str) -> Reply {
    Reply::json(
        200,
        &item(
            id,
            folder,
            name,
            &json!({"file": {"mimeType": "text/plain"}}),
        ),
    )
}

fn folder(id: &str, parent: &str, name: &str, children: u64) -> Reply {
    let facet = json!({"folder": {"childCount": children}});
    Reply::json(200, &item(id, parent, name, &facet))
}

fn accepted(monitor: &str) -> Reply {
    Reply::Http {
        status: 202,
        content_type: None,
        location: Some(monitor.to_owned()),
        body: Vec::new(),
    }
}

fn site() -> Arc<FakeGraph> {
    let graph = FakeGraph::new();
    graph.with_site();
    graph
}

/// The site with `/a.txt` (f1), the folder `/Reports` (d1) and no other item
/// at the addresses that `missing` names.
fn library(missing: &[&str]) -> Arc<FakeGraph> {
    let graph = site();
    let get = Method::GET;
    graph.on(
        get.clone(),
        &format!("{DRIVE}/root:/a.txt"),
        vec![file("f1", "", "a.txt")],
    );
    graph.on(
        get.clone(),
        &format!("{DRIVE}/root:/Reports"),
        vec![folder("d1", "", "Reports", 3)],
    );
    for path in missing {
        graph.on(
            get.clone(),
            &format!("{DRIVE}/root:{path}"),
            vec![Reply::status(404)],
        );
    }
    graph
}

fn changes(graph: &FakeGraph) -> usize {
    graph
        .requests()
        .iter()
        .filter(|(method, _)| method != Method::GET)
        .count()
}

fn body(bytes: &[u8]) -> Value {
    serde_json::from_slice(bytes).expect("a JSON body")
}

// ---------------------------------------------------------------------- paths

#[tokio::test]
async fn a_path_names_a_library_by_its_address_or_its_title() {
    for path in [
        "Shared Documents/a.txt",
        "/shared documents/a.txt",
        "Documents/a.txt",
        "/teams/project/Shared Documents/a.txt",
        "/drives/drive-docs/root:/a.txt",
    ] {
        let api = client(&library(&[]));
        let info = ok(&api, None, "get_file_info", json!({"path": path})).await;
        assert_eq!(
            info,
            json!({
                "path": "Shared Documents/a.txt", "kind": "file", "size": 12,
                "media_type": "text/plain", "id": "f1",
                "created": "2026-01-02T03:04:05Z", "created_by": "Ann",
                "modified": "2026-02-03T04:05:06Z", "modified_by": "Bo",
                "link": "https://tenant.sharepoint.com/teams/project/f1",
            }),
            "{path}"
        );
    }
}

/// No spelling leads out of the site's libraries, and nothing is changed.
#[tokio::test]
async fn a_path_that_leads_out_is_refused() {
    for (path, cause) in [
        ("Shared Documents/../secret.txt", "must not contain"),
        ("Shared Documents/./a.txt", "must not contain"),
        ("Shared Documents/x%2f..%2fa.txt", "encoded separator"),
        ("Shared Documents/%2E%2E/a.txt", "encoded separator"),
        ("Shared Documents/x%5Ca.txt", "encoded separator"),
        ("Shared Documents\\a.txt", "cannot have"),
        ("Shared Documents/a\u{202e}txt.exe", "cannot have"),
        ("Shared Documents/a:b", "cannot have"),
        (
            "https://tenant.sharepoint.com/teams/project/a.txt",
            "is a link",
        ),
        ("/sites/other/Shared Documents/a.txt", "another site"),
        ("/teams/project2/Shared Documents/a.txt", "another site"),
        (
            "Other library/a.txt",
            "The libraries are: Shared Documents, Private Docs",
        ),
        // The library is named by its address behind the address of the site.
        ("/teams/project/Documents/a.txt", "The libraries are"),
        ("/drives/drive-docs/root:/a.txt", "able to read the path"),
        ("Shared Documents", "whole document library"),
    ] {
        let graph = library(&[]);
        let api = client(&graph);
        let arguments = json!({"path": path, "is_folder": false, "direct_children": 0});
        let sentence = refused(&api, None, "delete_file", arguments).await;
        assert!(sentence.contains(cause), "{path}: {sentence}");
        assert_eq!(changes(&graph), 0, "{path}");
    }
    let api = client(&site());
    let path = json!({"path": "/drives/drive-elsewhere/root:/a.txt"});
    let sentence = refused(&api, None, "get_file_info", path).await;
    assert!(sentence.contains("does not use"), "{sentence}");
}

/// A percent sign that encodes no separator is a part of the name.
#[tokio::test]
async fn a_path_is_never_decoded() {
    let graph = site();
    graph.on(
        Method::GET,
        &format!("{DRIVE}/root:/50%25%20off%20%2523.txt"),
        vec![file("f2", "", "50% off %23.txt")],
    );
    let api = client(&graph);
    let path = json!({"path": "Shared Documents/50% off %23.txt"});
    let info = ok(&api, None, "get_file_info", path).await;
    assert_eq!(info["path"], "Shared Documents/50% off %23.txt");
}

#[tokio::test]
async fn a_shortcut_to_another_drive_is_not_followed() {
    let shortcut = item(
        "s1",
        "",
        "link",
        &json!({"folder": {"childCount": 1}, "remoteItem": {"id": "x"}}),
    );
    let mut inside = item("s2", "/link", "b.txt", &json!({"file": {}}));
    inside["parentReference"]["driveId"] = json!("drive-elsewhere");
    for (path, answer) in [("link", shortcut), ("link/b.txt", inside)] {
        for (tool, arguments) in [
            (
                "get_file_info",
                json!({"path": format!("Shared Documents/{path}")}),
            ),
            (
                "delete_file",
                json!({"path": format!("Shared Documents/{path}"), "is_folder": true, "direct_children": 1}),
            ),
            (
                "copy_file",
                json!({"path": format!("Shared Documents/{path}"), "destination_folder": "Shared Documents/Reports"}),
            ),
        ] {
            let graph = library(&[]);
            graph.on(
                Method::GET,
                &format!("{DRIVE}/root:/{path}"),
                vec![Reply::json(200, &answer)],
            );
            let sentence = refused(&client(&graph), None, tool, arguments).await;
            assert!(
                sentence.contains("shortcut to another drive"),
                "{tool}: {sentence}"
            );
            assert_eq!(changes(&graph), 0);
        }
    }
}

// --------------------------------------------------------------------- search

const SEARCH: &str = "/root/search(q='it''s%20plan%20b')";

#[tokio::test]
async fn a_search_looks_in_every_library_and_drops_what_is_kept_elsewhere() {
    let graph = site();
    let get = Method::GET;
    graph.on(
        get.clone(),
        &format!("{DRIVE}{SEARCH}"),
        vec![Reply::json(
            200,
            &json!({"value": [
                {"id": "f1", "parentReference": {"driveId": "drive-docs"}},
                {"id": "far", "parentReference": {"driveId": "drive-elsewhere"}},
                {"id": "s1", "remoteItem": {"id": "x"}},
                {"id": "gone"},
                {"id": "moved"},
            ]}),
        )],
    );
    graph.on(
        get.clone(),
        &format!("{OTHER}{SEARCH}"),
        vec![Reply::json(200, &json!({"value": [{"id": "p1"}]}))],
    );
    graph.on(
        get.clone(),
        &format!("{DRIVE}/items/f1"),
        vec![file("f1", "/My%20Reports", "a.txt")],
    );
    graph.on(
        get.clone(),
        &format!("{DRIVE}/items/gone"),
        vec![Reply::status(404)],
    );
    let mut moved = item("moved", "", "m.txt", &json!({"file": {}}));
    moved["parentReference"]["driveId"] = json!("drive-elsewhere");
    graph.on(
        get.clone(),
        &format!("{DRIVE}/items/moved"),
        vec![Reply::json(200, &moved)],
    );
    let mut private = item("p1", "", "p.txt", &json!({"file": {}}));
    private["parentReference"] =
        json!({"driveId": "drive-priv", "path": "/drives/drive-priv/root:"});
    graph.on(
        get,
        &format!("{OTHER}/items/p1"),
        vec![Reply::json(200, &private)],
    );
    let api = client(&graph);
    let answer = ok(&api, None, "search_files", json!({"query": "it's plan/b"})).await;
    let paths: Vec<&str> = answer["results"]
        .as_array()
        .expect("results")
        .iter()
        .map(|hit| hit["path"].as_str().expect("a path"))
        .collect();
    assert_eq!(
        paths,
        ["Shared Documents/My Reports/a.txt", "Private Docs/p.txt"]
    );
    assert_eq!(answer["more"], false);
}

#[tokio::test]
async fn a_search_in_a_folder_stays_in_it_and_says_when_there_is_more() {
    let graph = library(&[]);
    graph.on(
        Method::GET,
        &format!("{DRIVE}/items/d1/search(q='plan')"),
        vec![Reply::json(
            200,
            &json!({"value": [{"id": "f1"}, {"id": "f2"}]}),
        )],
    );
    graph.on(
        Method::GET,
        &format!("{DRIVE}/items/f1"),
        vec![file("f1", "/Reports", "a.txt")],
    );
    let api = client(&graph);
    let arguments = json!({"query": "plan", "folder": "Documents/Reports", "limit": 1});
    let answer = ok(&api, None, "search_files", arguments).await;
    assert_eq!(answer["results"].as_array().map(Vec::len), Some(1));
    assert_eq!(answer["more"], true);

    for (arguments, cause) in [
        (json!({"query": " / "}), "at least one word"),
        (json!({"query": "x", "limit": 51}), "at most 50"),
        (
            json!({"query": "x", "folder": "Documents/a.txt"}),
            "is not a folder",
        ),
        (json!({}), "query is required"),
    ] {
        let sentence = refused(&client(&library(&[])), None, "search_files", arguments).await;
        assert!(sentence.contains(cause), "{sentence}");
    }
}

// ----------------------------------------------------------------------- save

#[tokio::test]
async fn the_original_bytes_are_saved_and_no_file_is_replaced() {
    let host = FakeHost::new();
    host.with_object("bucket", "taken.txt", b"old");
    let graph = library(&[]);
    graph.on(
        Method::GET,
        &format!("{DRIVE}/items/f1/content"),
        vec![Reply::bytes(b"\x00\xffraw")],
    );
    let api = client(&graph);
    let shared = host.shared();
    let arguments = json!({"path": "Documents/a.txt", "bucket": "bucket"});
    let saved = ok(&api, Some(&shared), "save_file_to_artifacts", arguments).await;
    assert_eq!(saved["filepath"], "/bucket/a.txt");
    assert_eq!(saved["size"], 5);
    assert_eq!(saved["source"], "Shared Documents/a.txt");
    assert_eq!(
        host.object("bucket", "a.txt").as_deref(),
        Some(&b"\x00\xffraw"[..])
    );

    for (arguments, cause) in [
        (
            json!({"path": "Documents/a.txt", "bucket": "bucket", "filename": "taken.txt"}),
            "already exists",
        ),
        (
            json!({"path": "Documents/a.txt", "bucket": "bucket", "filename": "../x"}),
            "not a name",
        ),
        (
            json!({"path": "Documents/Reports", "bucket": "bucket"}),
            "is not a file",
        ),
    ] {
        let sentence = refused(&api, Some(&shared), "save_file_to_artifacts", arguments).await;
        assert!(sentence.contains(cause), "{sentence}");
    }
    assert_eq!(
        host.object("bucket", "taken.txt").as_deref(),
        Some(&b"old"[..])
    );
}

#[tokio::test]
async fn a_file_over_the_limit_is_not_downloaded() {
    let graph = site();
    let big = item(
        "f9",
        "",
        "big.bin",
        &json!({"file": {}, "size": 60_000_000}),
    );
    graph.on(
        Method::GET,
        &format!("{DRIVE}/root:/big.bin"),
        vec![Reply::json(200, &big)],
    );
    let host = FakeHost::new().shared();
    let arguments = json!({"path": "Documents/big.bin", "bucket": "bucket"});
    let sentence = refused(
        &client(&graph),
        Some(&host),
        "save_file_to_artifacts",
        arguments,
    )
    .await;
    assert!(sentence.contains("50 MiB"), "{sentence}");
}

// -------------------------------------------------------------------- changes

#[tokio::test]
async fn a_folder_is_created_once_and_never_replaces_one() {
    let graph = library(&["/Reports/2026", "/None"]);
    let children = format!("{DRIVE}/items/d1/children");
    graph.on(
        Method::POST,
        &children,
        vec![Reply::json(
            201,
            &json!({"id": "d2", "webUrl": "https://tenant.sharepoint.com/d2"}),
        )],
    );
    let api = client(&graph);
    let made = ok(
        &api,
        None,
        "create_folder",
        json!({"path": "Documents/Reports/2026"}),
    )
    .await;
    assert_eq!(
        made,
        json!({"id": "d2", "link": "https://tenant.sharepoint.com/d2", "path": "Shared Documents/Reports/2026"})
    );
    let sent = graph.only(&Method::POST, &children);
    assert_eq!(
        body(&sent.body),
        json!({"name": "2026", "folder": {}, "@microsoft.graph.conflictBehavior": "fail"})
    );
    for (path, cause) in [
        ("Documents/Reports", "exists already"),
        ("Documents", "names a whole document library"),
        ("Documents/None/x", "create it with create_folder first"),
        ("Documents/a.txt/x", "is not a folder"),
        ("Documents/Reports/x.", "not a name"),
    ] {
        let graph = library(&["/None"]);
        graph.on(
            Method::GET,
            &format!("{DRIVE}/root"),
            vec![folder("root", "", "root", 2)],
        );
        let sentence = refused(
            &client(&graph),
            None,
            "create_folder",
            json!({"path": path}),
        )
        .await;
        assert!(sentence.contains(cause), "{path}: {sentence}");
        assert_eq!(changes(&graph), 0, "{path}");
    }
}

#[tokio::test]
async fn a_move_and_a_new_name_carry_the_version_and_forbid_a_replacement() {
    let target = format!("{DRIVE}/items/f1");
    for (arguments, free, sent_body, path) in [
        (
            json!({"destination_folder": "Documents/Reports"}),
            "/Reports/a.txt",
            json!({"parentReference": {"id": "d1"}}),
            "Shared Documents/Reports/a.txt",
        ),
        (
            json!({"new_name": "b.txt"}),
            "/b.txt",
            json!({"name": "b.txt"}),
            "Shared Documents/b.txt",
        ),
        (
            json!({"destination_folder": "Documents/Reports", "new_name": "b.txt"}),
            "/Reports/b.txt",
            json!({"name": "b.txt", "parentReference": {"id": "d1"}}),
            "Shared Documents/Reports/b.txt",
        ),
    ] {
        let graph = library(&[free]);
        graph.on(
            Method::PATCH,
            &target,
            vec![Reply::json(200, &json!({"id": "f1"}))],
        );
        let mut arguments = arguments;
        arguments["path"] = json!("Documents/a.txt");
        let moved = ok(&client(&graph), None, "move_file", arguments).await;
        assert_eq!(moved["path"], path);
        let sent = graph.only(&Method::PATCH, &target);
        assert_eq!(sent.headers[IF_MATCH], "\"f1,1\"");
        let mut expected = sent_body;
        expected["@microsoft.graph.conflictBehavior"] = json!("fail");
        assert_eq!(body(&sent.body), expected);
    }
}

/// The same item in another case is a new name, not a taken one.
#[tokio::test]
async fn a_new_name_can_differ_in_case_only() {
    let graph = library(&[]);
    graph.on(
        Method::GET,
        &format!("{DRIVE}/root:/A.txt"),
        vec![file("f1", "", "a.txt")],
    );
    let target = format!("{DRIVE}/items/f1");
    graph.on(
        Method::PATCH,
        &target,
        vec![Reply::json(200, &json!({"id": "f1"}))],
    );
    let arguments = json!({"path": "Documents/a.txt", "new_name": "A.txt"});
    ok(&client(&graph), None, "move_file", arguments).await;
    assert_eq!(graph.count(&Method::PATCH, &target), 1);
}

#[tokio::test]
async fn a_move_that_cannot_be_is_refused_before_it_is_sent() {
    for (arguments, cause) in [
        (
            json!({"path": "Documents/a.txt"}),
            "to move, new_name to rename",
        ),
        (
            json!({"path": "Documents/a.txt", "new_name": "a/b"}),
            "not a name",
        ),
        (
            json!({"path": "Documents/a.txt", "new_name": "a.txt"}),
            "is there already",
        ),
        (
            json!({"path": "Documents/a.txt", "new_name": "Reports"}),
            "exists already",
        ),
        (
            json!({"path": "Documents/none", "new_name": "b"}),
            "no file or folder",
        ),
        (
            json!({"path": "Documents/a.txt", "destination_folder": "Documents/none"}),
            "does not exist",
        ),
        (
            json!({"path": "Documents/a.txt", "destination_folder": "Private Docs"}),
            "copy it with copy_file",
        ),
        (
            json!({"path": "Documents/Reports", "destination_folder": "Documents/reports/sub"}),
            "into itself",
        ),
    ] {
        let graph = library(&["/none"]);
        let mut root = item(
            "root",
            "",
            "root",
            &json!({"folder": {"childCount": 0}, "root": {}}),
        );
        root["parentReference"] = json!({"driveId": "drive-priv"});
        graph.on(
            Method::GET,
            &format!("{OTHER}/root"),
            vec![Reply::json(200, &root)],
        );
        let sentence = refused(&client(&graph), None, "move_file", arguments.clone()).await;
        assert!(sentence.contains(cause), "{arguments}: {sentence}");
        assert_eq!(changes(&graph), 0, "{arguments}");
    }
}

fn copy_arguments() -> Value {
    json!({"path": "Documents/a.txt", "destination_folder": "Documents/Reports"})
}

fn copying(monitor: &str) -> Arc<FakeGraph> {
    let graph = library(&["/Reports/a.txt"]);
    graph.on(
        Method::POST,
        &format!("{DRIVE}/items/f1/copy"),
        vec![accepted(monitor)],
    );
    graph
}

/// The token never goes to the address that tells how far a copy is.
#[tokio::test(start_paused = true)]
async fn a_copy_is_followed_to_its_end_without_the_token() {
    let graph = copying(&format!("https://{MONITOR}?key=1"));
    graph.on(
        Method::GET,
        MONITOR,
        vec![
            Reply::json(202, &json!({"status": "inProgress"})),
            Reply::status(500),
            Reply::json(200, &json!({"status": "completed", "resourceId": "f7"})),
        ],
    );
    let done = ok(&client(&graph), None, "copy_file", copy_arguments()).await;
    assert_eq!(
        done,
        json!({"status": "completed", "path": "Shared Documents/Reports/a.txt", "id": "f7"})
    );
    let sent = graph.only(&Method::POST, &format!("{DRIVE}/items/f1/copy"));
    assert_eq!(
        sent.url.query(),
        Some("@microsoft.graph.conflictBehavior=fail")
    );
    assert_eq!(
        body(&sent.body),
        json!({"name": "a.txt", "parentReference": {"driveId": "drive-docs", "id": "d1"}})
    );
    let seen = graph.seen.lock().expect("seen");
    let looks: Vec<_> = seen.iter().filter(|seen| seen.key == MONITOR).collect();
    assert_eq!(looks.len(), 3);
    for look in looks {
        assert!(!look.headers.contains_key(AUTHORIZATION));
    }
}

#[tokio::test(start_paused = true)]
async fn a_copy_that_is_not_done_in_time_still_runs() {
    let graph = copying(&format!("https://{MONITOR}"));
    graph.on(
        Method::GET,
        MONITOR,
        vec![Reply::json(202, &json!({"status": "inProgress"}))],
    );
    let answer = ok(&client(&graph), None, "copy_file", copy_arguments()).await;
    assert_eq!(answer["status"], "in_progress");
    assert!(graph.count(&Method::GET, MONITOR) < 12);

    // An address that is not the organization's is not asked at all.
    for monitor in [
        "https://evil.example/monitor",
        "http://tenant.sharepoint.com/m",
        "https://tenant.sharepoint.com.evil.example/m",
        "https://other.sharepoint.com/m",
        "https://tenantx.sharepoint.com/m",
        "x",
    ] {
        let graph = copying(monitor);
        let answer = ok(&client(&graph), None, "copy_file", copy_arguments()).await;
        assert_eq!(answer["status"], "in_progress", "{monitor}");
        let elsewhere = |seen: &super::sharepoint_content_tests::Seen| {
            seen.url.host_str() != Some("graph.microsoft.com")
        };
        assert!(!graph.seen.lock().expect("seen").iter().any(elsewhere));
    }
}

#[tokio::test(start_paused = true)]
async fn a_copy_that_fails_says_why() {
    for (error, cause) in [
        (json!({"code": "nameAlreadyExists"}), "is not replaced"),
        (json!({"code": "quotaLimitReached"}), "(quotaLimitReached)"),
        (
            json!({"code": "x y <z>"}),
            "could not finish the copy to 'Shared Documents/Reports/a.txt'. A part",
        ),
    ] {
        let graph = copying(&format!("https://{MONITOR}"));
        graph.on(
            Method::GET,
            MONITOR,
            vec![Reply::json(
                200,
                &json!({"status": "failed", "error": error}),
            )],
        );
        let sentence = refused(&client(&graph), None, "copy_file", copy_arguments()).await;
        assert!(sentence.contains(cause), "{sentence}");
    }
    // A taken name is seen before the copy is sent.
    let graph = library(&[]);
    graph.on(
        Method::GET,
        &format!("{DRIVE}/root:/Reports/a.txt"),
        vec![file("f8", "/Reports", "a.txt")],
    );
    let sentence = refused(&client(&graph), None, "copy_file", copy_arguments()).await;
    assert!(sentence.contains("exists already"), "{sentence}");
    assert_eq!(changes(&graph), 0);
}

/// The person who approves reads what is deleted, so it must be true.
#[tokio::test]
async fn a_deletion_says_what_it_deletes_and_is_checked() {
    for (path, id, is_folder, children) in [
        ("Documents/a.txt", "f1", false, 0),
        ("Documents/Reports", "d1", true, 3),
    ] {
        let graph = library(&[]);
        let target = format!("{DRIVE}/items/{id}");
        graph.on(Method::DELETE, &target, vec![Reply::status(204)]);
        let arguments = json!({"path": path, "is_folder": is_folder, "direct_children": children});
        let gone = ok(&client(&graph), None, "delete_file", arguments).await;
        assert_eq!(gone["deleted"], true);
        let sent = graph.only(&Method::DELETE, &target);
        assert_eq!(sent.headers[IF_MATCH], format!("\"{id},1\"").as_str());
    }
    for (arguments, cause) in [
        (
            json!({"path": "Documents/Reports", "is_folder": false, "direct_children": 0}),
            "is a folder with 3 direct children",
        ),
        (
            json!({"path": "Documents/Reports", "is_folder": true, "direct_children": 2}),
            "is_folder true and direct_children 3",
        ),
        (
            json!({"path": "Documents/a.txt", "is_folder": true, "direct_children": 0}),
            "is a file",
        ),
        (json!({"path": "Documents/a.txt"}), "is required"),
        (
            json!({"path": "Documents/none", "is_folder": false, "direct_children": 0}),
            "no file or folder",
        ),
    ] {
        let graph = library(&["/none"]);
        let sentence = refused(&client(&graph), None, "delete_file", arguments).await;
        assert!(sentence.contains(cause), "{sentence}");
        assert_eq!(changes(&graph), 0);
    }
    let graph = site();
    let notebook = item(
        "n1",
        "",
        "Notes",
        &json!({"folder": {"childCount": 2}, "package": {"type": "oneNote"}}),
    );
    graph.on(
        Method::GET,
        &format!("{DRIVE}/root:/Notes"),
        vec![Reply::json(200, &notebook)],
    );
    let arguments = json!({"path": "Documents/Notes", "is_folder": true, "direct_children": 2});
    let sentence = refused(&client(&graph), None, "delete_file", arguments).await;
    assert!(
        sentence.contains("neither a file nor a folder"),
        "{sentence}"
    );
}

/// Every change is sent once, whatever the answer; one that Microsoft did not
/// confirm is not known, also behind a 503 (#5063).
#[tokio::test]
async fn a_change_is_sent_once_and_its_failure_has_one_cause() {
    let changes: [(&str, Value, Method, &str); 4] = [
        (
            "create_folder",
            json!({"path": "Documents/new"}),
            Method::POST,
            "/items/root/children",
        ),
        (
            "move_file",
            json!({"path": "Documents/a.txt", "new_name": "new"}),
            Method::PATCH,
            "/items/f1",
        ),
        (
            "copy_file",
            copy_arguments(),
            Method::POST,
            "/items/f1/copy",
        ),
        (
            "delete_file",
            json!({"path": "Documents/a.txt", "is_folder": false, "direct_children": 0}),
            Method::DELETE,
            "/items/f1",
        ),
    ];
    for (tool, arguments, method, key) in changes {
        let key = format!("{DRIVE}{key}");
        let prepared = |reply: Reply| {
            let graph = library(&["/new", "/Reports/a.txt"]);
            graph.on(
                Method::GET,
                &format!("{DRIVE}/root"),
                vec![folder("root", "", "root", 2)],
            );
            graph.on(method.clone(), &key, vec![reply]);
            graph
        };
        for (reply, cause) in [
            (Reply::status(409), CONFLICT),
            (Reply::status(412), "somebody changed the item in between"),
            (Reply::status(423), "the item is locked"),
            (Reply::status(429), RATE_LIMITED),
            (Reply::status(500), UNKNOWN),
            (Reply::status(503), UNKNOWN),
            (Reply::Fail(SharePointClientErrorCode::Timeout), UNKNOWN),
            (
                Reply::Fail(SharePointClientErrorCode::ConnectionLost),
                UNKNOWN,
            ),
        ] {
            let graph = prepared(reply);
            let error = err(&client(&graph), None, tool, arguments.clone()).await;
            assert!(error.message.contains(cause), "{tool}: {error}");
            assert_eq!(error.message.contains(UNKNOWN), cause == UNKNOWN, "{tool}");
            assert_eq!(
                error.retry.should_retry,
                cause == RATE_LIMITED,
                "{tool}: {error}"
            );
            assert_eq!(graph.count(&method, &key), 1, "{tool}");
        }
        let graph = prepared(Reply::status(403));
        let sentence = refused(&client(&graph), None, tool, arguments.clone()).await;
        assert!(sentence.contains(FORBIDDEN), "{tool}: {sentence}");
        assert!(
            sentence.contains("Sites.ReadWrite.All"),
            "{tool}: {sentence}"
        );
        let graph = prepared(Reply::status(401));
        let error = err(&client(&graph), None, tool, arguments.clone()).await;
        assert!(
            delegated_authorization_requirement(&error).is_some(),
            "{tool}"
        );
    }
}

/// A refused read names the permission to read.
#[tokio::test]
async fn a_refused_read_names_its_permission() {
    let graph = site();
    graph.on(
        Method::GET,
        &format!("{DRIVE}/root:/a.txt"),
        vec![Reply::status(403)],
    );
    let path = json!({"path": "Documents/a.txt"});
    let sentence = refused(&client(&graph), None, "get_file_info", path).await;
    assert!(sentence.contains("Sites.Read.All"), "{sentence}");
}

/// Each tool of the family is on one side of the Access setting, and on the
/// side its own code says: only a tool that changes nothing in the site reads.
#[test]
fn every_tool_is_on_the_side_of_the_access_setting_that_it_says() {
    let read_only = Map::from_iter([("access".to_owned(), json!("read_only"))]);
    let scope = AccessScope::of("sharepoint", &read_only)
        .expect("the contract has the type")
        .expect("the type has the setting");
    for (name, changes_site) in super::families::sharepoint::tools::tools_by_access() {
        assert_eq!(scope.withholds(name), changes_site, "{name}");
    }
}
