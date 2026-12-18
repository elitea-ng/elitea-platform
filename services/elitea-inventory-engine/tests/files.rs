//! The engine reads a source's files on demand (#3974): `read_file`,
//! `search_code` and `get_entity_content` over fixture trees (no network),
//! the bounds, path safety, the document ACL, refusals, every source type
//! ingestion reads, and an investigation whose model reads a file, cites its
//! lines, and leaves no checkout behind (answered, failed or stopped).

use elitea_content_source::{Acl, Caller, Principal, PrincipalKind};
use elitea_engine_core::errors::{EngineError, ErrorType};
use elitea_engine_core::stream::StopSignal;
use elitea_inventory_engine::files::{Checkout, EXPANDED_SOURCES, Limits, Opener, SourceFiles};
use elitea_inventory_engine::graph::{Citation, Graph};
use elitea_inventory_engine::ingest::source::{DEFAULT_SOURCE_TYPES, Source};
use elitea_inventory_engine::investigate::{ChatModel, Question, Reach, investigate};
use elitea_inventory_engine::retrieval::view::GraphView;
use elitea_model_client::chat::{ChatRequest, ChatResponse, ToolCall};
use serde_json::{Map, Value, json};
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};

/// Removes its directory when dropped: the checkout's guard.
struct Wipe(PathBuf);

impl Drop for Wipe {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.0);
    }
}

fn write(root: &Path, path: &str, bytes: &[u8]) {
    let full = root.join(path);
    std::fs::create_dir_all(full.parent().expect("a parent")).expect("dirs");
    std::fs::write(full, bytes).expect("write");
}

/// The fixture repository every source "clones".
fn fixture_files() -> Vec<(&'static str, Vec<u8>)> {
    let mut refund = String::new();
    for n in 1..=40 {
        writeln!(refund, "line {n} of refund").expect("a String takes writes");
    }
    vec![
        ("src/refund.py", refund.into_bytes()),
        (
            "src/app.py",
            b"def hello():\n    return issue_refund()\n".to_vec(),
        ),
        ("docs/guide.md", b"# Guide\nRefunds are manual.\n".to_vec()),
        ("vendor/lib.py", b"refund = 1\n".to_vec()),
        ("src/logo.py", b"x\0\x01binary".to_vec()),
        ("secret/plan.md", b"refund plan\n".to_vec()),
        (".git/config", b"[core]\n".to_vec()),
    ]
}

/// The checkouts made so far, and how many are still on disk.
#[derive(Default)]
struct Made {
    roots: Mutex<Vec<PathBuf>>,
    kinds: Mutex<Vec<String>>,
    count: AtomicUsize,
}

impl Made {
    fn alive(&self) -> usize {
        self.roots
            .lock()
            .expect("lock")
            .iter()
            .filter(|root| root.exists())
            .count()
    }
}

fn opener(tag: &str, made: &Arc<Made>) -> Opener {
    let (tag, made) = (tag.to_owned(), Arc::clone(made));
    Arc::new(move |source: Source| {
        let n = made.count.fetch_add(1, Ordering::SeqCst);
        let root = std::env::temp_dir().join(format!(
            "inv-files-{tag}-{}-{n}-{}",
            std::process::id(),
            source.name
        ));
        let _ = std::fs::remove_dir_all(&root);
        for (path, bytes) in fixture_files() {
            write(&root, path, &bytes);
        }
        // A link out of the tree: never listed, never read.
        #[cfg(unix)]
        let _ = std::os::unix::fs::symlink("/etc/hosts", root.join("src/hosts.py"));
        made.roots.lock().expect("lock").push(root.clone());
        made.kinds
            .lock()
            .expect("lock")
            .push(source.kind.name().to_owned());
        let branch = source.active_branch();
        Box::pin(async move { Checkout::open(root.clone(), branch, Wipe(root)).await })
    })
}

fn allowed() -> Vec<String> {
    DEFAULT_SOURCE_TYPES
        .iter()
        .map(|t| (*t).to_owned())
        .collect()
}

/// One source of each kind ingestion reads, and one the facade refused.
fn expanded() -> Value {
    json!([
        {"toolkit_id": 101, "type": "github", "name": "repo",
         "github_configuration": {"base_url": "https://api.github.com", "access_token": "ghp_t"},
         "repository": "o/r", "exclude_patterns": "vendor/*"},
        {"toolkit_id": 102, "type": "github", "name": "app-repo",
         "github_configuration": {"base_url": "https://api.github.com", "app_id": "1", "app_private_key": "k"},
         "repository": "o/app"},
        {"toolkit_id": 103, "type": "ado_repos", "name": "ado",
         "ado_configuration": {"organization_url": "https://dev.azure.com/org", "token": "t"},
         "project": "P", "repository_id": "R"},
        {"toolkit_id": 104, "type": "github", "name": "blocked",
         "error": "this deployment may not reach that repository host (the Git host allowlist refuses it)"},
    ])
}

fn params(sources: Value) -> Map<String, Value> {
    let mut params = Map::new();
    params.insert(EXPANDED_SOURCES.to_owned(), sources);
    params
}

fn view() -> GraphView {
    let mut graph = Graph::new();
    let cite = |path: &str, start: i64, end: i64, source: &str| Citation {
        file_path: path.to_owned(),
        line_start: Some(start),
        line_end: Some(end),
        source_toolkit: Some(source.to_owned()),
        ..Citation::default()
    };
    graph.add_entity(
        "fn-refund",
        "issue_refund",
        "function",
        Some(&cite("src/refund.py", 3, 5, "repo")),
        None,
    );
    graph.add_entity(
        "fn-gone",
        "removed_fn",
        "function",
        Some(&cite("src/gone.py", 1, 2, "repo")),
        None,
    );
    let mut view = GraphView::new(graph, 1);
    view.restricted.insert(
        ("repo".to_owned(), "secret/plan.md".to_owned()),
        Acl::Restricted {
            principals: vec![Principal {
                kind: PrincipalKind::User,
                id: "1".to_owned(),
            }],
        },
    );
    view
}

fn caller(user: &str) -> Caller {
    Caller {
        user_id: Some(user.to_owned()),
        ..Caller::default()
    }
}

fn files(tag: &str, made: &Arc<Made>, limits: Limits) -> SourceFiles {
    SourceFiles::from_params(
        &params(expanded()),
        &allowed(),
        opener(tag, made),
        caller("2"),
        &view(),
        limits,
    )
    .expect("the call carries sources")
}

fn message(outcome: Result<String, EngineError>) -> String {
    match outcome {
        Ok(text) => panic!("expected a refusal, got: {text}"),
        Err(error) => error.message,
    }
}

#[tokio::test]
async fn read_file_returns_numbered_lines_in_the_untrusted_envelope() {
    let made = Arc::new(Made::default());
    let files = files("read", &made, Limits::default());
    let text = files
        .read_file("repo", "src/app.py", None, None)
        .await
        .expect("reads");
    assert!(
        text.starts_with("repo:src/app.py lines 1-2 of 2\n"),
        "{text}"
    );
    assert!(
        text.contains("<untrusted source=\"inventory:file\""),
        "{text}"
    );
    assert!(
        text.contains("     2\t    return issue_refund()\n"),
        "{text}"
    );
    assert!(
        text.ends_with("Cite it as: Source: repo - src/app.py:1-2"),
        "{text}"
    );

    // A range, and the cited form `path:start-end`.
    let range = files
        .read_file("repo", "src/refund.py:10-12", None, None)
        .await
        .expect("reads");
    assert!(range.contains("lines 10-12 of 40"), "{range}");
    assert!(range.contains("    10\tline 10 of refund"), "{range}");
    assert!(!range.contains("line 13 of refund"), "{range}");
    let touched = files.touched();
    assert_eq!(touched.len(), 2);
    assert_eq!((touched[1].line_start, touched[1].line_end), (10, 12));
    // One source was checked out, once, for both reads.
    assert_eq!(made.count.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn a_long_file_is_cut_with_a_marker_that_says_where_to_read_on() {
    let made = Arc::new(Made::default());
    let limits = Limits {
        max_bytes: 100,
        ..Limits::default()
    };
    let text = files("cut", &made, limits)
        .read_file("repo", "src/refund.py", None, None)
        .await
        .expect("reads");
    assert!(text.contains("lines 1-4 of 40"), "{text}");
    assert!(
        text.contains("[truncated at line 4 to stay within 100 bytes: read on with line_start=5]"),
        "{text}"
    );
}

#[tokio::test]
async fn refusals_name_what_is_wrong() {
    let made = Arc::new(Made::default());
    let files = files("refusals", &made, Limits::default());
    let cases = [
        (
            "repo",
            "src/missing.py",
            "is not a file of source 'repo' (branch main)",
        ),
        (
            "repo",
            "../etc/passwd",
            "is not a path inside source 'repo'",
        ),
        ("repo", ".git/config", "is not a path inside source 'repo'"),
        (
            "repo",
            "vendor/lib.py",
            "outside the configured scope of source 'repo'",
        ),
        ("repo", "src/hosts.py", "is not a file of source 'repo'"),
        ("repo", "src/logo.py", "binary file"),
        ("repo", "src", "is a directory of source 'repo'"),
        (
            "repo",
            "secret/plan.md",
            "is not available to you in source 'repo'",
        ),
        (
            "nope",
            "src/app.py",
            "no source named 'nope'; the sources are: repo, app-repo, ado, blocked",
        ),
        (
            "blocked",
            "src/app.py",
            "source 'blocked' cannot be read: this deployment may not reach that repository host",
        ),
    ];
    for (source, path, needle) in cases {
        let refusal = message(files.read_file(source, path, None, None).await);
        assert!(refusal.contains(needle), "{source}/{path}: {refusal}");
        assert!(!refusal.contains("ghp_t"), "{refusal}");
    }
    let past = message(files.read_file("repo", "src/app.py", Some(9), None).await);
    assert!(past.contains("past the end"), "{past}");
}

#[tokio::test]
async fn a_failed_checkout_is_a_named_refusal_without_the_credential() {
    let failing: Opener = Arc::new(|source: Source| {
        Box::pin(async move {
            Err(EngineError::new(
                ErrorType::Runtime,
                format!(
                    "the git host refused the credential for '{}': check the token's access",
                    source.name
                ),
            ))
        })
    });
    let files = SourceFiles::from_params(
        &params(expanded()),
        &allowed(),
        failing,
        Caller::default(),
        &view(),
        Limits::default(),
    )
    .expect("sources");
    let refusal = message(files.read_file("repo", "src/app.py", None, None).await);
    assert_eq!(
        refusal,
        "source 'repo' could not be fetched: the git host refused the credential for 'repo': check the token's access"
    );
}

#[tokio::test]
async fn the_reads_of_a_question_are_bounded() {
    let made = Arc::new(Made::default());
    let limits = Limits {
        max_reads: 2,
        ..Limits::default()
    };
    let files = files("cap", &made, limits);
    for _ in 0..2 {
        files
            .read_file("repo", "src/app.py", None, None)
            .await
            .expect("within the allowance");
    }
    let refusal = message(files.read_file("repo", "src/app.py", None, None).await);
    assert!(refusal.contains("used its 2 file reads"), "{refusal}");
    let searched = message(files.search_code(None, "refund", None, None).await);
    assert!(searched.contains("used its 2 file reads"), "{searched}");
}

#[tokio::test]
async fn search_code_is_bounded_scoped_and_respects_the_acl() {
    let made = Arc::new(Made::default());
    let files = files("search", &made, Limits::default());
    let text = files
        .search_code(Some("repo"), "REFUND", None, Some(3))
        .await
        .expect("searches");
    assert!(
        text.starts_with("3 match(es) for 'REFUND' (the first 3;"),
        "{text}"
    );
    assert!(
        text.contains("<untrusted source=\"inventory:search\""),
        "{text}"
    );
    assert!(!text.contains("vendor/lib.py"), "out of scope: {text}");
    assert!(
        !text.contains("secret/plan.md"),
        "hidden from the caller: {text}"
    );

    let docs = files
        .search_code(Some("repo"), "manual", Some("docs/*"), None)
        .await
        .expect("searches");
    assert!(
        docs.contains("repo:docs/guide.md:2: Refunds are manual."),
        "{docs}"
    );

    // Every source when none is named; the refused one is said.
    let all = files
        .search_code(None, "Refunds are manual", None, None)
        .await
        .expect("searches");
    for source in ["repo", "app-repo", "ado"] {
        assert!(all.contains(&format!("{source}:docs/guide.md:2:")), "{all}");
    }
    assert!(all.contains("source 'blocked' cannot be read"), "{all}");

    // The caller the document names sees it.
    let admitted = SourceFiles::from_params(
        &params(expanded()),
        &allowed(),
        opener("search-acl", &made),
        caller("1"),
        &view(),
        Limits::default(),
    )
    .expect("sources");
    let plan = admitted
        .read_file("repo", "secret/plan.md", None, None)
        .await
        .expect("visible to user 1");
    assert!(plan.contains("refund plan"), "{plan}");
}

#[tokio::test]
async fn get_entity_content_reads_the_cited_span_or_says_why_not() {
    let made = Arc::new(Made::default());
    let files = files("entity", &made, Limits::default());
    let text = files
        .entity_content(&view(), "issue_refund")
        .await
        .expect("reads");
    assert!(
        text.starts_with(
            "Content of 'issue_refund'\nLocation: src/refund.py:3-5\nSource: repo\n\n"
        ),
        "{text}"
    );
    assert!(text.contains("     3\tline 3 of refund"), "{text}");
    assert!(!text.contains("line 6 of refund"), "{text}");
    assert!(!text.contains("may not be accessible locally"), "{text}");

    let gone = message(files.entity_content(&view(), "removed_fn").await);
    assert!(
        gone.starts_with("The content of 'removed_fn' (Location: src/gone.py:1-2, Source: repo) could not be read:"),
        "{gone}"
    );
    assert!(gone.contains("is not a file of source 'repo'"), "{gone}");
    let unknown = message(files.entity_content(&view(), "zzz-nothing").await);
    assert_eq!(unknown, "Entity 'zzz-nothing' not found");
}

/// Every source type ingestion reads is readable with no per-type tool: a
/// GitHub token, a GitHub App and an Azure DevOps source each go to the same
/// checkout path, with their own credential (the opener receives the
/// expanded source, as the clone does).
#[tokio::test]
async fn every_ingestible_source_type_is_readable() {
    let made = Arc::new(Made::default());
    let files = files("types", &made, Limits::default());
    for source in ["repo", "app-repo", "ado"] {
        let text = files
            .read_file(source, "docs/guide.md", None, None)
            .await
            .unwrap_or_else(|e| panic!("{source}: {}", e.message));
        assert!(text.contains("Refunds are manual."), "{text}");
    }
    assert_eq!(
        *made.kinds.lock().expect("lock"),
        ["github", "github", "ado_repos"]
    );
    // A GitHub App source parses to the clone config the App path mints a
    // token for (#3886): not refused, and its credential is the App's.
    let app = Source::parse(Some(&expanded()[1]), &allowed()).expect("an App source parses");
    let config = app.repo_config().expect("maps");
    assert_eq!(config["provider_config"]["app_id"], json!("1"));
}

#[tokio::test]
async fn the_checkouts_are_removed_when_the_reader_drops() {
    let made = Arc::new(Made::default());
    let files = files("drop", &made, Limits::default());
    files
        .read_file("repo", "src/app.py", None, None)
        .await
        .expect("reads");
    files
        .read_file("ado", "src/app.py", None, None)
        .await
        .expect("reads");
    assert_eq!(made.alive(), 2);
    drop(files);
    assert_eq!(made.alive(), 0, "every checkout is wiped");
}

#[test]
fn a_call_without_sources_has_no_reader() {
    let made = Arc::new(Made::default());
    for raw in [json!([]), json!(null), json!("not json")] {
        assert!(
            SourceFiles::from_params(
                &params(raw),
                &allowed(),
                opener("none", &made),
                Caller::default(),
                &view(),
                Limits::default(),
            )
            .is_none()
        );
    }
}

// ------------------------------------------------------------ investigate

fn call(id: usize, name: &str, arguments: &Value) -> ChatResponse {
    ChatResponse {
        tool_calls: vec![ToolCall {
            id: format!("c{id}"),
            name: name.to_owned(),
            arguments: arguments.to_string(),
        }],
        ..ChatResponse::default()
    }
}

/// A model that reads `src/refund.py` lines 3-5, then answers citing them;
/// `fail` makes the second call fail, `stop` requests a stop instead.
fn reading_model(
    seen: Arc<Mutex<Vec<ChatRequest>>>,
    fail: bool,
    stop: Option<StopSignal>,
) -> ChatModel {
    let rounds = Arc::new(AtomicUsize::new(0));
    ChatModel {
        name: "m".to_owned(),
        chat: Arc::new(move |request: ChatRequest| {
            seen.lock().expect("lock").push(request.clone());
            let round = rounds.fetch_add(1, Ordering::SeqCst);
            let stop = stop.clone();
            Box::pin(async move {
                match round {
                    0 => Ok(call(
                        0,
                        "read_file",
                        &json!({"source": "repo", "path": "src/refund.py", "line_start": 3, "line_end": 5}),
                    )),
                    _ if fail => Err(EngineError::new(ErrorType::Runtime, "the gateway refused")),
                    _ if stop.is_some() => {
                        if let Some(stop) = stop {
                            stop.request();
                        }
                        Ok(call(1, "list_entity_types", &json!({})))
                    }
                    _ => Ok(ChatResponse {
                        content:
                            "Refunds are issued line by line.\nSource: repo - src/refund.py:3-5"
                                .to_owned(),
                        ..ChatResponse::default()
                    }),
                }
            })
        }),
        turns: None,
        policy: elitea_conversation::Policy::for_model("m", false, false),
    }
}

fn reach(files: SourceFiles) -> Reach {
    Reach {
        files: Some(Arc::new(files)),
        ..Reach::graph_only()
    }
}

fn question() -> Question {
    Question {
        text: "How are refunds issued?".to_owned(),
        ..Question::default()
    }
}

#[tokio::test]
async fn investigate_reads_a_file_and_cites_its_lines() {
    let made = Arc::new(Made::default());
    let seen = Arc::new(Mutex::new(Vec::new()));
    let model = reading_model(Arc::clone(&seen), false, None);
    let result = investigate(
        &question(),
        Arc::new(view()),
        &model,
        &reach(files("ask", &made, Limits::default())),
        None,
        &StopSignal::default(),
    )
    .await
    .expect("investigates");
    assert_eq!(result.tool_calls[0]["tool"], json!("read_file"));
    let preview = result.tool_calls[0]["output_preview"]
        .as_str()
        .unwrap_or_default();
    // The read is recorded by its header only: no file text is kept.
    assert!(
        preview.starts_with("repo:src/refund.py lines 3-5 of 40\n[file text not recorded: "),
        "{preview}"
    );
    assert!(!preview.contains("line 3 of refund"), "{preview}");
    assert_eq!(
        result.citations,
        [
            json!({"source_toolkit": "repo", "file_path": "src/refund.py", "line_start": 3, "line_end": 5})
        ]
    );
    // The tools were offered for the sources, with the prompt's section.
    let requests = seen.lock().expect("lock").clone();
    let offered: Vec<&str> = requests[0].tools.iter().map(|t| t.name.as_str()).collect();
    for tool in ["read_file", "search_code", "get_entity_content"] {
        assert!(offered.contains(&tool), "{offered:?}");
    }
    let system = format!("{:?}", requests[0].messages[0]);
    assert!(system.contains("## Reading source files"), "{system}");
    assert!(system.contains("- ado (ado_repos)"), "{system}");
    assert!(
        system.contains("- blocked (github): cannot be read"),
        "{system}"
    );
    assert!(!system.contains("ghp_t"), "no credential in the prompt");
    assert_eq!(made.alive(), 0, "the checkout is removed after an answer");
}

#[tokio::test]
async fn the_checkout_is_removed_after_a_failure_and_a_stop() {
    let made = Arc::new(Made::default());
    let model = reading_model(Arc::new(Mutex::new(Vec::new())), true, None);
    let failed = investigate(
        &question(),
        Arc::new(view()),
        &model,
        &reach(files("fail", &made, Limits::default())),
        None,
        &StopSignal::default(),
    )
    .await
    .expect("a failed model call is a result");
    assert_eq!(failed.error.as_deref(), Some("the gateway refused"));
    assert_eq!(made.count.load(Ordering::SeqCst), 1, "the file was read");
    assert_eq!(made.alive(), 0, "the checkout is removed after a failure");

    let stop = StopSignal::default();
    let model = reading_model(Arc::new(Mutex::new(Vec::new())), false, Some(stop.clone()));
    let stopped = investigate(
        &question(),
        Arc::new(view()),
        &model,
        &reach(files("stop", &made, Limits::default())),
        None,
        &stop,
    )
    .await;
    assert!(stopped.is_err_and(|e| e == EngineError::cancelled()));
    assert_eq!(made.count.load(Ordering::SeqCst), 2);
    assert_eq!(made.alive(), 0, "the checkout is removed after a stop");
}

// #3974 review: a read whose time runs out while its source is being fetched
// cancels the fetch, and the question does not fetch that source again.
#[tokio::test]
async fn a_fetch_that_outlasts_a_read_is_not_started_again() {
    let fetches = Arc::new(AtomicUsize::new(0));
    let slow: Opener = {
        let fetches = Arc::clone(&fetches);
        Arc::new(move |_source: Source| {
            fetches.fetch_add(1, Ordering::SeqCst);
            Box::pin(async move {
                tokio::time::sleep(std::time::Duration::from_secs(30)).await;
                Err(EngineError::new(ErrorType::Runtime, "unreachable"))
            })
        })
    };
    let limits = Limits {
        read_timeout: std::time::Duration::from_millis(50),
        ..Limits::default()
    };
    let files = SourceFiles::from_params(
        &params(expanded()),
        &allowed(),
        slow,
        Caller::default(),
        &view(),
        limits,
    )
    .expect("sources");
    let first = message(files.read_file("repo", "src/app.py", None, None).await);
    assert!(first.contains("took longer than"), "{first}");
    let second = message(files.read_file("repo", "src/app.py", None, None).await);
    assert!(
        second.contains("source 'repo' could not be fetched in the time a read has"),
        "{second}"
    );
    assert_eq!(fetches.load(Ordering::SeqCst), 1, "fetched once");
}

// #3974 review: a source the engine may not clone (its git-host allowlist)
// is refused before any read, so its toolkit's own read tools stay offered.
#[tokio::test]
async fn a_source_the_engine_may_not_clone_is_refused_up_front() {
    let made = Arc::new(Made::default());
    let files = files("refusing", &made, Limits::default()).refusing(|source| {
        if source.name == "ado" {
            Err("the host is not on the git-host allowlist".to_owned())
        } else {
            Ok(())
        }
    });
    assert!(!files.reads("103", "ado"));
    assert!(files.reads("101", "repo"));
    let refusal = message(files.read_file("ado", "src/app.py", None, None).await);
    assert_eq!(
        refusal,
        "source 'ado' cannot be read: the host is not on the git-host allowlist"
    );
    assert_eq!(made.count.load(Ordering::SeqCst), 0, "nothing was fetched");
}

// #3974 review: a file cut at the per-file size says its line total is a
// floor, and a line beyond the cut is not "past the end".
#[tokio::test]
async fn a_file_cut_at_its_size_limit_does_not_claim_its_length() {
    let made = Arc::new(Made::default());
    let limits = Limits {
        max_file_bytes: 100,
        ..Limits::default()
    };
    let files = files("cut-file", &made, limits);
    let text = files
        .read_file("repo", "src/refund.py", None, None)
        .await
        .expect("reads");
    assert!(text.contains(" of at least "), "{text}");
    assert!(
        text.contains("only its first 100 bytes can be read"),
        "{text}"
    );
    let beyond = message(
        files
            .read_file("repo", "src/refund.py", Some(30), None)
            .await,
    );
    assert!(
        beyond.contains("is beyond what can be read of 'src/refund.py'"),
        "{beyond}"
    );
}

/// #4008: `read_file`, `search_code` and `get_entity_content` called directly
/// as `inventory_search` tools answer with Ask's reader over the call's
/// sources, in the untrusted envelope, and remove the checkout when the call's
/// reader drops. Any other tool is not a direct file read. Before,
/// `get_entity_content` was not a direct file read: it answered the location
/// only.
#[tokio::test]
async fn the_direct_read_tools_answer_with_asks_reader_and_leave_no_checkout() {
    use elitea_inventory_engine::investigate::direct_file_call;
    let made = Arc::new(Made::default());
    let view = view();
    let reader = files("direct", &made, Limits::default());
    let arguments = |value: Value| value.as_object().cloned().unwrap_or_default();
    let read = direct_file_call(
        Some(&reader),
        &view,
        "read_file",
        &arguments(json!({"source": "repo", "path": "src/app.py", "line_start": 2})),
    )
    .await
    .expect("read_file is a direct file tool")
    .expect("the file is read");
    assert!(read.contains("repo:src/app.py lines 2-2 of 2"), "{read}");
    assert!(read.contains("inventory:file"), "{read}");
    assert!(read.contains("return issue_refund()"), "{read}");
    let found = direct_file_call(
        Some(&reader),
        &view,
        "search_code",
        &arguments(json!({"source": "repo", "query": "REFUNDS ARE"})),
    )
    .await
    .expect("search_code is a direct file tool")
    .expect("the search runs");
    assert!(found.contains("docs/guide.md"), "{found}");
    assert!(found.contains("inventory:search"), "{found}");
    let hidden = direct_file_call(
        Some(&reader),
        &view,
        "read_file",
        &arguments(json!({"source": "repo", "path": "secret/plan.md"})),
    )
    .await
    .expect("read_file is a direct file tool");
    assert!(message(hidden).contains("not available to you"));
    let content = direct_file_call(
        Some(&reader),
        &view,
        "get_entity_content",
        &arguments(json!({"entity_name": "issue_refund"})),
    )
    .await
    .expect("get_entity_content is a direct file tool")
    .expect("the cited span is read");
    assert!(content.contains("Location: src/refund.py:3-5"), "{content}");
    assert!(content.contains("     3\tline 3 of refund"), "{content}");
    assert!(
        direct_file_call(Some(&reader), &view, "get_entity_details", &Map::new())
            .await
            .is_none()
    );
    assert!(
        made.alive() >= 1,
        "the call's checkout exists while it reads"
    );
    drop(reader);
    assert_eq!(made.alive(), 0, "the checkout is removed with the call");
    let none = direct_file_call(
        None,
        &view,
        "read_file",
        &arguments(json!({"path": "a.py"})),
    )
    .await
    .expect("read_file is a direct file tool")
    .expect("answered in band");
    assert!(none.contains("no source files can be read"), "{none}");
}
