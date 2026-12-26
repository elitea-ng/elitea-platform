//! Issue #4116: file listings on a large repository.
//!
//! The fixture is a recorded-shape GitHub API built in memory, so the
//! repository does not carry megabytes of JSON: a monorepo whose recursive
//! tree is over 8 MiB and over 10,000 files (the shape of elitea-platform's
//! own, 8,771,766 bytes and 27,964 files), a repository whose tree is over
//! 8 MiB with few files, and one whose recursive answer GitHub truncated.
//! Bodies stream in 64 KiB chunks, as the network gives them.

use std::sync::{Arc, Mutex};

use adk_core::{ErrorCategory, ReadonlyContext, Toolset};
use adk_tool::SimpleToolContext;
use async_trait::async_trait;
use bytes::Bytes;
use serde_json::{Value, json};

use elitea_connectors::transport::{
    HeaderMap, Request, Response, ResponseBody, StatusCode, Transport, TransportError,
};

use super::families::github::client::{
    GitHubApi, GitHubClient, GitHubClientErrorCode, GitHubFileScope, GitHubListingError,
};
use super::families::github::config::GitHubToolkitConfig;
use super::families::github::tools::test_build_with_api;
use super::families::github::tree::{test_project_tree_files, test_retained_paths};
use super::policy::ToolAdmissionPolicy;

const REPO: &str = "/api/v3/repos/EliteaAI/elitea-platform";
/// The monorepo's file count: over the 10,000 a listing returns.
const MONOREPO_FILES: usize = 28_000;
/// The few-files repository's count, within the listing's limits.
const FAT_FILES: usize = 1_500;

fn sha(digit: char) -> String {
    digit.to_string().repeat(40)
}

/// One entry as GitHub answers it, with the fields the listing skips.
fn entry(path: &str, kind: &str, sha: &str, padding: usize) -> Value {
    json!({
        "path": path,
        "mode": if kind == "tree" { "040000" } else { "100644" },
        "type": kind,
        "sha": sha,
        "size": 1_024,
        "url": format!("https://github.example.test/api/v3/repos/EliteaAI/elitea-platform/git/blobs/{sha}{}", "#".repeat(padding)),
    })
}

fn tree(entries: &[Value], truncated: bool) -> Vec<u8> {
    serde_json::to_vec(&json!({
        "sha": sha('0'),
        "url": "https://github.example.test/tree",
        "tree": entries,
        "truncated": truncated,
    }))
    .expect("tree fixture")
}

/// The monorepo's recursive tree: deep paths, over 8 MiB.
fn monorepo_recursive() -> Vec<u8> {
    let blob = sha('b');
    let mut entries = Vec::with_capacity(MONOREPO_FILES + 2);
    entries.push(entry("apps", "tree", &sha('a'), 0));
    for index in 0..MONOREPO_FILES {
        entries.push(entry(
            &format!(
                "apps/service-{:03}/src/generated/module_{index:05}.rs",
                index % 300
            ),
            "blob",
            &blob,
            100,
        ));
    }
    tree(&entries, false)
}

/// A tree over 8 MiB that holds only `FAT_FILES` files (GitHub's per-entry
/// fields are what is large), under `prefix`.
fn fat_recursive(prefix: &str) -> Vec<u8> {
    let blob = sha('b');
    let entries: Vec<Value> = (0..FAT_FILES)
        .map(|index| entry(&format!("{prefix}{index:04}.txt"), "blob", &blob, 6_000))
        .collect();
    tree(&entries, false)
}

/// Answers one repository's routes; `None` is a 404.
type Route = Box<dyn Fn(&str, bool) -> Option<Vec<u8>> + Send + Sync>;

struct LargeRepository {
    route: Route,
    seen: Mutex<Vec<String>>,
}

struct Chunked(Bytes);

#[async_trait]
impl ResponseBody for Chunked {
    async fn chunk(&mut self) -> Result<Option<Bytes>, TransportError> {
        if self.0.is_empty() {
            return Ok(None);
        }
        let size = self.0.len().min(64 * 1_024);
        Ok(Some(self.0.split_to(size)))
    }
}

#[async_trait]
impl Transport for LargeRepository {
    async fn execute(&self, request: Request) -> Result<Response, TransportError> {
        let path = request.url().path().to_owned();
        let recursive = request
            .url()
            .query_pairs()
            .any(|(key, value)| key == "recursive" && value == "1");
        self.seen.lock().expect("seen").push(format!(
            "{path}{}",
            if recursive { "?recursive" } else { "" }
        ));
        let (status, body) = match (self.route)(&path, recursive) {
            Some(body) => (StatusCode::OK, body),
            None => (StatusCode::NOT_FOUND, b"{}".to_vec()),
        };
        Ok(Response::new(
            status,
            HeaderMap::new(),
            Box::new(Chunked(Bytes::from(body))),
        ))
    }
}

fn branch(tree_sha: &str) -> Vec<u8> {
    serde_json::to_vec(&json!({"commit": {"sha": "c", "commit": {"tree": {"sha": tree_sha}}}}))
        .expect("branch fixture")
}

/// elitea-platform's shape: `apps/elitea-docs/whats-new` is a small folder of
/// a repository whose whole tree is over every limit.
fn monorepo() -> Route {
    Box::new(|path, recursive| {
        let trees = format!("{REPO}/git/trees/");
        if path == format!("{REPO}/branches/main") {
            return Some(branch(&sha('1')));
        }
        let tree_sha = path.strip_prefix(&trees)?;
        let blob = sha('b');
        match (tree_sha, recursive) {
            (root, true) if root == sha('1') => Some(monorepo_recursive()),
            (root, false) if root == sha('1') => Some(tree(
                &[
                    entry("README.md", "blob", &blob, 0),
                    entry("apps", "tree", &sha('2'), 0),
                ],
                false,
            )),
            (apps, false) if apps == sha('2') => Some(tree(
                &[
                    entry("elitea-docs", "tree", &sha('3'), 0),
                    entry("elitea-web", "tree", &sha('4'), 0),
                ],
                false,
            )),
            (docs, false) if docs == sha('3') => Some(tree(
                &[
                    entry("astro.config.mjs", "blob", &blob, 0),
                    entry("whats-new", "tree", &sha('5'), 0),
                ],
                false,
            )),
            (whats_new, true) if whats_new == sha('5') => Some(tree(
                &[
                    entry("2026-12-01-one.md", "blob", &blob, 0),
                    entry("archive", "tree", &sha('6'), 0),
                    entry("archive/2026-11-01-two.md", "blob", &blob, 0),
                ],
                false,
            )),
            _ => None,
        }
    })
}

/// A tree over 8 MiB with few files: the root and its folder `data`.
fn fat() -> Route {
    Box::new(|path, recursive| {
        if path == format!("{REPO}/branches/main") {
            return Some(branch(&sha('1')));
        }
        let tree_sha = path.strip_prefix(&format!("{REPO}/git/trees/"))?;
        match (tree_sha, recursive) {
            (root, true) if root == sha('1') => Some(fat_recursive("")),
            (root, false) if root == sha('1') => {
                Some(tree(&[entry("data", "tree", &sha('2'), 0)], false))
            }
            (data, true) if data == sha('2') => Some(fat_recursive("")),
            _ => None,
        }
    })
}

/// GitHub truncated the root's recursive answer; `src`'s is whole, and
/// `src/deep`'s is cut again.
fn truncated() -> Route {
    Box::new(|path, recursive| {
        if path == format!("{REPO}/branches/main") {
            return Some(branch(&sha('1')));
        }
        let tree_sha = path.strip_prefix(&format!("{REPO}/git/trees/"))?;
        let blob = sha('b');
        match (tree_sha, recursive) {
            (root, true) if root == sha('1') => Some(tree(
                &[
                    entry("README.md", "blob", &blob, 0),
                    entry("src/partial.rs", "blob", &blob, 0),
                ],
                true,
            )),
            (root, false) if root == sha('1') => Some(tree(
                &[
                    entry("README.md", "blob", &blob, 0),
                    entry("docs", "tree", &sha('2'), 0),
                    entry("src", "tree", &sha('3'), 0),
                ],
                false,
            )),
            (docs, true) if docs == sha('2') => {
                Some(tree(&[entry("guide.md", "blob", &blob, 0)], false))
            }
            (src, true) if src == sha('3') => Some(tree(
                &[
                    entry("lib.rs", "blob", &blob, 0),
                    entry("deep/cut.rs", "blob", &blob, 0),
                ],
                true,
            )),
            (src, false) if src == sha('3') => Some(tree(
                &[
                    entry("lib.rs", "blob", &blob, 0),
                    entry("deep", "tree", &sha('4'), 0),
                ],
                false,
            )),
            (deep, true) if deep == sha('4') => Some(tree(
                &[
                    entry("a.rs", "blob", &blob, 0),
                    entry("b.rs", "blob", &blob, 0),
                ],
                false,
            )),
            _ => None,
        }
    })
}

fn config(tools: &[&str]) -> GitHubToolkitConfig {
    GitHubToolkitConfig::parse(
        json!({
            "github_configuration": {
                "base_url": "https://github.example.test/api/v3/",
                "access_token": "fixture-token"
            },
            "repository": "https://github.example.test/EliteaAI/elitea-platform.git",
            "active_branch": "main",
            "base_branch": "main",
            "selected_tools": tools,
            "embedding_model": null
        })
        .as_object()
        .expect("settings"),
    )
    .expect("config")
}

const LISTING_TOOLS: [&str; 3] = [
    "list_files_in_main_branch",
    "list_files_in_bot_branch",
    "get_files_from_directory",
];

fn client(route: Route) -> (Arc<dyn GitHubApi>, Arc<LargeRepository>) {
    let transport = Arc::new(LargeRepository {
        route,
        seen: Mutex::new(Vec::new()),
    });
    let client = GitHubClient::test_with_transport(config(&LISTING_TOOLS), transport.clone())
        .expect("client");
    (Arc::new(client), transport)
}

async fn run_tool(
    api: &Arc<dyn GitHubApi>,
    name: &str,
    arguments: Value,
) -> adk_core::Result<Value> {
    let selected = LISTING_TOOLS.map(ToOwned::to_owned);
    let toolset = test_build_with_api(
        "team-github",
        "EliteaAI/elitea-platform",
        &selected,
        &Arc::new(
            ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::default()).expect("policy"),
        ),
        api,
    )
    .expect("toolset");
    let context = Arc::new(SimpleToolContext::new("github-listing-test"));
    let readonly: Arc<dyn ReadonlyContext> = context.clone();
    let tools = toolset.tools(readonly).await.expect("tools");
    let tool = tools
        .iter()
        .find(|tool| tool.name() == name)
        .expect("listing tool");
    tool.execute(context, arguments).await
}

#[test]
fn the_monorepo_fixture_is_over_both_old_limits() {
    let body = monorepo_recursive();
    assert!(body.len() > 8 * 1_024 * 1_024, "{} bytes", body.len());
    const { assert!(MONOREPO_FILES > 10_000) };
    let fat = fat_recursive("");
    assert!(fat.len() > 8 * 1_024 * 1_024, "{} bytes", fat.len());
}

#[tokio::test]
async fn a_small_folder_of_a_large_repository_lists_its_own_subtree() {
    let (api, transport) = client(monorepo());
    let listed = run_tool(
        &api,
        "get_files_from_directory",
        json!({"directory_path": "/apps/elitea-docs/whats-new/"}),
    )
    .await
    .expect("a small folder lists");
    assert_eq!(
        listed,
        json!([
            "apps/elitea-docs/whats-new/2026-12-01-one.md",
            "apps/elitea-docs/whats-new/archive/2026-11-01-two.md"
        ])
    );
    // The whole repository's tree is never read for a folder.
    let seen = transport.seen.lock().expect("seen");
    let root_recursive = format!("{REPO}/git/trees/{}?recursive", sha('1'));
    assert!(!seen.contains(&root_recursive), "{seen:?}");
}

#[tokio::test]
async fn a_folder_that_is_not_there_is_a_clear_not_found() {
    let (api, _) = client(monorepo());
    for missing in [
        "apps/no-such-app",
        "README.md",
        "apps/elitea-docs/astro.config.mjs/x",
    ] {
        let error = run_tool(
            &api,
            "get_files_from_directory",
            json!({"directory_path": missing}),
        )
        .await
        .expect_err("no such folder");
        assert_eq!(error.category, ErrorCategory::NotFound, "{missing}");
        assert_eq!(error.code, "github.resource.not_found", "{missing}");
        assert!(
            error.message.contains(&format!("no folder `{missing}`")),
            "{missing}: {}",
            error.message
        );
    }
}

#[tokio::test]
async fn whole_branch_listings_over_the_limits_are_cut_and_say_so() {
    let (api, _) = client(monorepo());
    for tool in ["list_files_in_bot_branch", "list_files_in_main_branch"] {
        let listed = run_tool(&api, tool, json!({})).await.expect("a cut list");
        let files = listed["files"].as_array().expect("files");
        assert!(!files.is_empty(), "{tool}");
        assert_eq!(listed["truncated"], true, "{tool}");
        assert_eq!(listed["files_shown"], files.len(), "{tool}");
        assert_eq!(listed["files_counted"], MONOREPO_FILES, "{tool}");
        let message = listed["message"].as_str().expect("message");
        for needle in [
            format!("first {} of 28000 files", files.len()),
            "get_files_from_directory".to_owned(),
            "search_code".to_owned(),
        ] {
            assert!(message.contains(&needle), "{tool}: {message}");
        }
        assert!(listed.to_string().chars().count() <= 200_000, "{tool}");
    }
}

/// #4246: about 4,000 files with long paths pass the character limit, not
/// the file limit.
#[test]
fn a_listing_over_the_character_limit_alone_is_cut_to_the_limit() {
    let blob = sha('b');
    let long = "nested-folder/".repeat(5);
    let answer = json!({
        "tree": (0..4_000)
            .map(|index| entry(&format!("{long}{index}.rs"), "blob", &blob, 0))
            .collect::<Vec<_>>(),
        "truncated": false,
    });
    let (listed, _) = test_project_tree_files(&answer, "src/").expect("a cut list");
    let shown = listed["files"].as_array().expect("files").len();
    assert!((2_000..4_000).contains(&shown), "{shown}");
    assert_eq!(listed["files"][0], format!("src/{long}0.rs"));
    assert_eq!(listed["files_counted"], 4_000);
    assert!(listed.to_string().chars().count() <= 200_000);
    let message = listed["message"].as_str().expect("message");
    assert!(message.contains("in this folder"), "{message}");
    assert!(message.contains("a sub-folder"), "{message}");
}

#[tokio::test]
async fn a_tree_over_8_mib_lists_within_the_projection_limits() {
    let (api, _) = client(fat());
    let whole = run_tool(&api, "list_files_in_bot_branch", json!({}))
        .await
        .expect("the whole branch lists");
    assert_eq!(whole.as_array().map(Vec::len), Some(FAT_FILES));
    assert_eq!(whole[0], "0000.txt");
    let folder = run_tool(
        &api,
        "get_files_from_directory",
        json!({"directory_path": "data"}),
    )
    .await
    .expect("the folder lists");
    assert_eq!(folder.as_array().map(Vec::len), Some(FAT_FILES));
    assert_eq!(folder[FAT_FILES - 1], "data/1499.txt");
}

#[tokio::test]
async fn a_tree_github_truncated_falls_back_to_reading_folder_by_folder() {
    let (api, transport) = client(truncated());
    let listed = api
        .list_repository_files(GitHubFileScope::BaseBranch, None, None)
        .await
        .expect("the walk lists");
    assert_eq!(
        listed,
        json!([
            "README.md",
            "docs/guide.md",
            "src/lib.rs",
            "src/deep/a.rs",
            "src/deep/b.rs"
        ])
    );
    // branch, root (cut, then one level), docs, src (cut, then one level),
    // src/deep.
    assert_eq!(transport.seen.lock().expect("seen").len(), 7);
}

#[test]
fn memory_is_bounded_by_the_projection_not_the_answer() {
    // Past the file limit the listing keeps counting and keeps no more paths.
    let blob = sha('b');
    let answer = json!({
        "tree": (0..12_000).map(|index| entry(&format!("{index}.rs"), "blob", &blob, 0)).collect::<Vec<_>>(),
        "truncated": false,
    });
    let (counted, kept, _) = test_retained_paths(&answer);
    assert_eq!((counted, kept), (12_000, 10_000));
    let (listed, _) = test_project_tree_files(&answer, "").expect("a cut list");
    assert_eq!(listed["files_shown"], 10_000);
    // Within it, exactly the listed paths are kept.
    let small = json!({"tree": [entry("a.rs", "blob", &blob, 50_000)], "truncated": false});
    assert_eq!(test_retained_paths(&small).0, 1);
    assert_eq!(test_retained_paths(&small).1, 1);
}

/// Review findings on #4119: edges a tree answer can take.
fn edges() -> Route {
    Box::new(|path, recursive| {
        if let Some(reference) = path.strip_prefix(&format!("{REPO}/branches/")) {
            let root = match reference {
                "many-folders" => sha('1'),
                "cut-ancestor" => sha('2'),
                "no-tree" => sha('3'),
                "huge-path" => sha('4'),
                "submodule" => sha('5'),
                _ => return None,
            };
            return Some(branch(&root));
        }
        let tree_sha = path.strip_prefix(&format!("{REPO}/git/trees/"))?;
        let blob = sha('b');
        match (tree_sha, recursive) {
            // Cut by GitHub, with more folders than one listing reads.
            (root, true) if root == sha('1') => {
                Some(tree(&[entry("README.md", "blob", &blob, 0)], true))
            }
            (root, false) if root == sha('1') => {
                let mut entries = vec![entry("README.md", "blob", &blob, 0)];
                entries.extend(
                    (0..300).map(|index| entry(&format!("pkg-{index:03}"), "tree", &sha('9'), 0)),
                );
                Some(tree(&entries, false))
            }
            // A level GitHub cut before the folder asked for.
            (root, false) if root == sha('2') => {
                Some(tree(&[entry("aaa", "tree", &sha('9'), 0)], true))
            }
            (root, true) if root == sha('3') => {
                Some(serde_json::to_vec(&json!({"truncated": false})).expect("no tree"))
            }
            (root, true) if root == sha('4') => Some(tree(
                &[entry(&"p".repeat(200_000), "blob", &blob, 0)],
                false,
            )),
            (root, false) if root == sha('5') => {
                Some(tree(&[entry("vendor", "commit", &sha('c'), 0)], false))
            }
            _ => None,
        }
    })
}

fn edge_client(reference: &str) -> Arc<dyn GitHubApi> {
    let mut settings = json!({
        "github_configuration": {
            "base_url": "https://github.example.test/api/v3/",
            "access_token": "fixture-token"
        },
        "repository": "https://github.example.test/EliteaAI/elitea-platform.git",
        "active_branch": reference,
        "base_branch": "main",
        "selected_tools": LISTING_TOOLS,
        "embedding_model": null
    });
    let settings = settings.as_object_mut().expect("settings");
    let config = GitHubToolkitConfig::parse(settings).expect("config");
    let transport = Arc::new(LargeRepository {
        route: edges(),
        seen: Mutex::new(Vec::new()),
    });
    Arc::new(GitHubClient::test_with_transport(config, transport).expect("client"))
}

#[tokio::test]
async fn too_many_folders_to_read_is_told_without_a_misleading_count() {
    let api = edge_client("many-folders");
    let error = run_tool(&api, "list_files_in_bot_branch", json!({}))
        .await
        .expect_err("refused");
    assert_eq!(error.category, ErrorCategory::Unsupported);
    assert_eq!(error.code, "github.response.resource_exhausted");
    assert!(
        error.message.contains("too large to read"),
        "{}",
        error.message
    );
    assert!(!error.message.contains("at least"), "{}", error.message);
    assert!(error.message.contains("search_code"), "{}", error.message);
}

#[tokio::test]
async fn a_cut_ancestor_is_not_told_as_the_folder_being_too_large() {
    let api = edge_client("cut-ancestor");
    let error = run_tool(
        &api,
        "get_files_from_directory",
        json!({"directory_path": "zzz/inner"}),
    )
    .await
    .expect_err("refused");
    assert_eq!(error.category, ErrorCategory::Unsupported);
    assert!(
        error
            .message
            .contains("A folder on the path to `zzz/inner`"),
        "{}",
        error.message
    );
}

#[tokio::test]
async fn an_answer_without_a_tree_or_with_a_huge_string_is_invalid_not_empty() {
    for reference in ["no-tree", "huge-path"] {
        let error = edge_client(reference)
            .list_repository_files(GitHubFileScope::ActiveBranch, None, None)
            .await
            .expect_err("not a tree");
        assert!(
            matches!(&error, GitHubListingError::Client(client) if client.code() == GitHubClientErrorCode::InvalidResponse),
            "{reference}: {error}"
        );
    }
}

#[tokio::test]
async fn a_submodule_is_told_as_a_submodule() {
    let api = edge_client("submodule");
    let error = run_tool(
        &api,
        "get_files_from_directory",
        json!({"directory_path": "vendor"}),
    )
    .await
    .expect_err("a submodule");
    assert_eq!(error.category, ErrorCategory::NotFound);
    assert!(
        error.message.contains("`vendor` is a git submodule"),
        "{}",
        error.message
    );
}

/// Another repository of the same token: its own default branch, never the
/// configured one.
fn other_repository() -> Route {
    Box::new(|path, recursive| {
        let other = "/api/v3/repos/EliteaAI/other";
        if path == other {
            return Some(br#"{"default_branch":"trunk"}"#.to_vec());
        }
        if path == format!("{other}/branches/trunk") {
            return Some(branch(&sha('1')));
        }
        let tree_sha = path.strip_prefix(&format!("{other}/git/trees/"))?;
        let blob = sha('b');
        match (tree_sha, recursive) {
            (root, true) if root == sha('1') => Some(tree(
                &[
                    entry("README.md", "blob", &blob, 0),
                    entry("lib", "tree", &sha('2'), 0),
                    entry("lib/mod.rs", "blob", &blob, 0),
                ],
                false,
            )),
            (root, false) if root == sha('1') => {
                Some(tree(&[entry("lib", "tree", &sha('2'), 0)], false))
            }
            (lib, true) if lib == sha('2') => {
                Some(tree(&[entry("mod.rs", "blob", &blob, 0)], false))
            }
            _ => None,
        }
    })
}

#[tokio::test]
async fn a_calls_repo_name_lists_that_repository_at_its_default_branch() {
    let (api, transport) = client(other_repository());
    let named = json!({"repo_name": "EliteaAI/other"});
    for tool in ["list_files_in_main_branch", "list_files_in_bot_branch"] {
        let listed = run_tool(&api, tool, named.clone())
            .await
            .unwrap_or_else(|error| panic!("{tool}: {error}"));
        assert_eq!(listed, json!(["README.md", "lib/mod.rs"]), "{tool}");
    }
    let folder = run_tool(
        &api,
        "get_files_from_directory",
        json!({"directory_path": "lib", "repo_name": "EliteaAI/other"}),
    )
    .await
    .expect("the folder lists");
    assert_eq!(folder, json!(["lib/mod.rs"]));
    let seen = transport.seen.lock().expect("seen");
    assert!(
        seen.iter().all(|path| path.contains("/EliteaAI/other")),
        "{seen:?}"
    );
    assert!(
        seen.iter().any(|path| path.ends_with("/branches/trunk")),
        "{seen:?}"
    );
}
