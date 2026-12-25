//! Ingestion against the Python engine's ids, over a checked-out tree, and
//! end to end: a source cloned from a real smart-HTTP git server on
//! loopback (`git http-backend`; `git` builds and serves the repository,
//! the engine never runs it) into PostgreSQL.
//!
//! The end-to-end tests need `INVENTORY_TEST_DSN` (see `graph_store.rs`) and
//! the `loopback-git-http` feature (`--all-features`).

use axum::body::{Body, to_bytes};
use axum::extract::{Request, State};
use axum::http::{HeaderValue, StatusCode};
use axum::response::Response;
use elitea_engine_core::stream::{Context, Line, StopSignal};
use elitea_inventory_engine::config::INGEST_NAMES;
use elitea_inventory_engine::graph::Graph;
use elitea_inventory_engine::ingest::ids::entity_id;
use elitea_inventory_engine::ingest::source::Source;
use elitea_inventory_engine::ingest::{self, ingest_tree};
use elitea_inventory_engine::store::{self, GraphKey, sources};
use elitea_object_ids::{ProjectId, ToolkitId};
use elitea_repo_ingest::IngestSettings;
use elitea_repo_ingest::artifact::ArtifactCaps;
use elitea_repo_ingest::egress::EgressPolicy;
use elitea_repo_ingest::limits::IngestLimits;
use serde_json::{Value, json};
use sqlx::postgres::PgPool;
use sqlx::{Connection, PgConnection};
use std::collections::BTreeMap;
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

const IDS: &str = include_str!("fixtures/ingest/entity_ids.json");

#[test]
fn entity_ids_are_the_python_pipeline_s() {
    let cases: Vec<Value> = serde_json::from_str(IDS).expect("entity_ids.json");
    assert!(cases.len() > 10);
    for case in cases {
        let path = case["file_path"].as_str();
        assert_eq!(
            entity_id(
                case["type"].as_str().expect("type"),
                case["name"].as_str().expect("name"),
                path
            ),
            case["id"].as_str().expect("id"),
            "{case}"
        );
    }
}

fn context() -> (
    Context,
    tokio::sync::mpsc::UnboundedReceiver<Line>,
    StopSignal,
) {
    let (sender, receiver) = tokio::sync::mpsc::unbounded_channel();
    let stop = StopSignal::default();
    (Context::new(sender, stop.clone()), receiver, stop)
}

fn scratch(name: &str) -> PathBuf {
    let dir = std::env::temp_dir().join(format!("inv-ingest-{name}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).expect("scratch");
    dir
}

fn write(root: &Path, path: &str, text: &[u8]) {
    let full = root.join(path);
    std::fs::create_dir_all(full.parent().expect("a parent")).expect("dirs");
    std::fs::write(full, text).expect("write");
}

fn source(extra: &Value) -> Source {
    let mut raw = json!({
        "toolkit_id": 5,
        "type": "github",
        "name": "repo",
        "github_configuration": {},
        "repository": "o/r",
    });
    if let (Value::Object(fields), Value::Object(more)) = (&mut raw, extra) {
        fields.extend(more.clone());
    }
    Source::parse(Some(&raw), &["github".to_owned()]).expect("a source")
}

/// The file nodes of a graph (`source_file`, `document_file`, …), by name.
fn file_names(graph: &Graph) -> Vec<String> {
    let mut names: Vec<String> = graph
        .nodes()
        .filter(|(_, n)| n["layer"] == json!("structure"))
        .filter_map(|(_, n)| n["name"].as_str().map(str::to_owned))
        .collect();
    names.sort_unstable();
    names
}

#[test]
fn a_tree_is_selected_as_the_loader_did_and_diffed_by_hash() {
    let root = scratch("tree");
    write(&root, "src/app.py", b"def hello():\n    return 1\n");
    write(&root, "src/vendor/lib.py", b"x = 1\n");
    write(&root, "README.md", b"# demo\n");
    write(&root, "logo.png", b"\x89PNG");
    write(&root, "empty.py", b"");
    // Not text: a NUL byte (a legacy-encoded file is decoded now, ADR-0030
    // decision 4; see doc-extract's tests).
    write(&root, "latin1.txt", b"caf\xe9\x00\n");
    write(&root, ".git/config", b"[core]\n");
    let (context, _lines, _) = context();
    let source = source(&json!({"exclude_patterns": "*/vendor/*"}));

    let mut graph = Graph::new();
    let first =
        ingest_tree(&mut graph, &source, &root, &BTreeMap::new(), &context).expect("ingests");
    assert_eq!(first.documents_processed, 2, "{first:?}");
    assert_eq!(first.skipped_blacklist, 1);
    assert_eq!(first.skipped_unsupported, 1, "logo.png");
    assert_eq!(first.skipped_empty, 1);
    assert_eq!(first.skipped_unreadable, 1, "a NUL byte");
    assert_eq!(
        first.hashes.keys().collect::<Vec<_>>(),
        ["README.md", "src/app.py"]
    );
    let app = graph
        .node(&entity_id("file", "src/app.py", Some("src/app.py")))
        .expect("the file node");
    assert_eq!(app["type"], json!("source_file"));
    assert_eq!(app["layer"], json!("structure"));
    assert_eq!(app["citations"][0]["doc_id"], json!("repo://src/app.py"));
    assert_eq!(app["line_count"], json!(3));

    // A second run: README unchanged, app.py changed, a new file, nothing
    // else gone.
    write(&root, "src/app.py", b"def hello():\n    return 2\n");
    write(&root, "src/new.go", b"package main\n");
    let second = ingest_tree(&mut graph, &source, &root, &first.hashes, &context).expect("ingests");
    assert_eq!(second.unchanged, 1);
    assert_eq!(second.documents_processed, 2);
    assert_eq!(file_names(&graph), ["README.md", "app.py", "new.go"]);
    let app = graph
        .node(&entity_id("file", "src/app.py", Some("src/app.py")))
        .expect("re-read");
    assert_eq!(
        app["citations"].as_array().map(Vec::len),
        Some(1),
        "the old citation went with the old content"
    );

    // A deleted file loses its node.
    std::fs::remove_file(root.join("README.md")).expect("rm");
    let third = ingest_tree(&mut graph, &source, &root, &second.hashes, &context).expect("ingests");
    assert_eq!(third.removed_files, 1);
    assert_eq!(file_names(&graph), ["app.py", "new.go"]);
    let _ = std::fs::remove_dir_all(&root);
}

#[test]
fn a_stop_ends_the_walk() {
    let root = scratch("stop");
    write(&root, "a.py", b"x = 1\n");
    let (context, _lines, stop) = context();
    stop.request();
    let stopped = ingest_tree(
        &mut Graph::new(),
        &source(&json!({})),
        &root,
        &BTreeMap::new(),
        &context,
    );
    assert!(stopped.is_err());
    let _ = std::fs::remove_dir_all(&root);
}

// ---------------------------------------------------------------------------
// End to end
// ---------------------------------------------------------------------------

fn git(dir: &Path, args: &[&str]) -> String {
    let out = Command::new("git")
        .args(args)
        .current_dir(dir)
        .env("GIT_CONFIG_NOSYSTEM", "1")
        .env("GIT_CONFIG_GLOBAL", "/dev/null")
        .env("GIT_AUTHOR_NAME", "t")
        .env("GIT_AUTHOR_EMAIL", "t@example.com")
        .env("GIT_COMMITTER_NAME", "t")
        .env("GIT_COMMITTER_EMAIL", "t@example.com")
        .output()
        .expect("git");
    assert!(
        out.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout).trim().to_owned()
}

/// Commit `files` to the work tree and refresh the served bare copy.
fn publish(root: &Path, files: &[(&str, Option<&str>)]) {
    let work = root.join("work");
    for (path, text) in files {
        match text {
            Some(text) => write(&work, path, text.as_bytes()),
            None => std::fs::remove_file(work.join(path)).expect("rm"),
        }
    }
    git(&work, &["add", "-A"]);
    git(&work, &["commit", "-q", "-m", "change"]);
    let served = root.join("served/o/r.git");
    git(
        &work,
        &[
            "push",
            "-q",
            "--force",
            served.to_str().expect("utf-8"),
            "main",
        ],
    );
}

fn repository(root: &Path) {
    let work = root.join("work");
    std::fs::create_dir_all(&work).expect("work");
    git(&work, &["init", "-q", "-b", "main"]);
    write(&work, "README.md", b"# demo\n");
    write(&work, "src/app.py", b"def hello():\n    return 1\n");
    git(&work, &["add", "."]);
    git(&work, &["commit", "-q", "-m", "one"]);
    let served = root.join("served");
    std::fs::create_dir_all(served.join("o")).expect("served");
    git(
        root,
        &[
            "clone",
            "-q",
            "--bare",
            work.to_str().expect("utf-8"),
            served.join("o/r.git").to_str().expect("utf-8"),
        ],
    );
}

/// What the CGI call needs from a request, read before any await (the body
/// is not `Sync`, so a borrow of the request cannot cross one).
fn request_parts(request: &Request) -> [String; 6] {
    let header = |name: &str| {
        request
            .headers()
            .get(name)
            .and_then(|v| v.to_str().ok())
            .map(str::to_owned)
            .unwrap_or_default()
    };
    [
        request.method().to_string(),
        request.uri().path().to_owned(),
        request.uri().query().unwrap_or_default().to_owned(),
        header("content-type"),
        header("git-protocol"),
        header("content-encoding"),
    ]
}

async fn handle(State(root): State<PathBuf>, request: Request) -> Response {
    let [method, path, query, content_type, protocol, encoding] = request_parts(&request);
    let body = to_bytes(request.into_body(), usize::MAX)
        .await
        .expect("body");
    let output = tokio::task::spawn_blocking(move || {
        let mut child = Command::new("git")
            .arg("http-backend")
            .env("GIT_PROJECT_ROOT", &root)
            .env("GIT_HTTP_EXPORT_ALL", "1")
            .env("GIT_CONFIG_NOSYSTEM", "1")
            .env("GIT_CONFIG_GLOBAL", "/dev/null")
            .env("REQUEST_METHOD", method)
            .env("PATH_INFO", path)
            .env("QUERY_STRING", query)
            .env("CONTENT_TYPE", content_type)
            .env("CONTENT_LENGTH", body.len().to_string())
            .env("GIT_PROTOCOL", protocol)
            .env("HTTP_CONTENT_ENCODING", encoding)
            .env("REMOTE_ADDR", "127.0.0.1")
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .expect("http-backend");
        let mut stdin = child.stdin.take().expect("stdin");
        stdin.write_all(&body).expect("body");
        drop(stdin);
        child.wait_with_output().expect("output").stdout
    })
    .await
    .expect("cgi");
    let split = output
        .windows(4)
        .position(|w| w == b"\r\n\r\n")
        .map(|i| (i, 4))
        .or_else(|| output.windows(2).position(|w| w == b"\n\n").map(|i| (i, 2)))
        .expect("CGI headers");
    let head = String::from_utf8_lossy(&output[..split.0]).to_string();
    let mut response = Response::new(Body::from(output[split.0 + split.1..].to_vec()));
    for line in head.lines() {
        let Some((name, value)) = line.split_once(':') else {
            continue;
        };
        let value = value.trim();
        if name.eq_ignore_ascii_case("status") {
            let code: u16 = value
                .split_whitespace()
                .next()
                .and_then(|c| c.parse().ok())
                .expect("status");
            *response.status_mut() = StatusCode::from_u16(code).expect("a status");
        } else {
            response.headers_mut().insert(
                axum::http::HeaderName::from_bytes(name.as_bytes()).expect("a name"),
                HeaderValue::from_str(value).expect("a value"),
            );
        }
    }
    response
}

async fn serve(root: &Path) -> u16 {
    let app = axum::Router::new()
        .fallback(handle)
        .with_state(root.join("served"));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let port = listener.local_addr().expect("addr").port();
    tokio::spawn(async move { axum::serve(listener, app).await.expect("serve") });
    port
}

fn settings(scratch: &Path, allowlist: &str) -> IngestSettings {
    IngestSettings {
        git_allowlist: EgressPolicy::parse(Some(allowlist)).named(&INGEST_NAMES),
        limits: IngestLimits {
            names: &INGEST_NAMES,
            ..IngestLimits::default()
        },
        scratch_path: scratch.to_path_buf(),
        artifact: ArtifactCaps::default(),
    }
}

fn dsn() -> Option<String> {
    if let Some(value) = std::env::var("INVENTORY_TEST_DSN")
        .ok()
        .filter(|v| !v.trim().is_empty())
    {
        return Some(value);
    }
    assert!(
        std::env::var("INVENTORY_REQUIRE_POSTGRES").is_err(),
        "INVENTORY_TEST_DSN is not set and INVENTORY_REQUIRE_POSTGRES is: the end-to-end ingestion tests must run"
    );
    eprintln!("INVENTORY_TEST_DSN is not set: the end-to-end ingestion tests did NOT run");
    None
}

async fn database(name: &str) -> Option<PgPool> {
    let dsn = dsn()?;
    let database = format!("invi_{name}");
    let mut admin = PgConnection::connect(&dsn).await.expect("connect");
    sqlx::query(sqlx::AssertSqlSafe(format!(
        "DROP DATABASE IF EXISTS {database} WITH (FORCE)"
    )))
    .execute(&mut admin)
    .await
    .expect("drop");
    sqlx::query(sqlx::AssertSqlSafe(format!("CREATE DATABASE {database}")))
        .execute(&mut admin)
        .await
        .expect("create");
    let options = store::connect_options(&dsn)
        .expect("dsn")
        .database(&database);
    let pool = PgPool::connect_with(options).await.expect("pool");
    store::migrate(&pool).await.expect("migrate");
    Some(pool)
}

fn loopback_source(port: u16) -> Source {
    source(&json!({"github_configuration": {"base_url": format!("http://127.0.0.1:{port}")}}))
}

/// The commit a completed run read, with its branch and time
/// (`get_index_status`).
#[cfg(feature = "loopback-git-http")]
fn assert_indexed_at_a_commit(status: &Value, source: &str, branch: &str) {
    let row = &status["sources"][source];
    assert!(
        row["commit_sha"]
            .as_str()
            .is_some_and(|commit| !commit.is_empty()),
        "{status}"
    );
    assert_eq!(row["indexed_branch"], json!(branch));
    assert!(row["indexed_at"].is_string(), "{status}");
}

#[cfg(feature = "loopback-git-http")]
#[tokio::test]
async fn a_source_is_cloned_ingested_and_re_ingested_incrementally() {
    let Some(pool) = database("e2e").await else {
        return;
    };
    let root = scratch("e2e");
    repository(&root);
    let port = serve(&root).await;
    let key = GraphKey::new(
        ProjectId::from_test_number(1),
        ToolkitId::from_test_number(10),
    )
    .expect("key");
    let settings = settings(&root.join("jobs"), "127.0.0.1");
    let (context, mut lines, _) = context();

    let first = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings,
        &ingest::RunOptions::default(),
        &context,
    )
    .await
    .expect("the first run");
    assert_eq!(first.documents_processed, 2);
    let (graph, revision) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    assert_eq!(file_names(&graph), ["README.md", "app.py"]);
    assert_eq!(revision, 1);
    let status = sources::status_document(&pool, key).await.expect("status");
    assert_eq!(status["sources"]["5"]["status"], json!("completed"));
    assert_eq!(status["sources"]["5"]["documents_processed"], json!(2));
    assert_eq!(status["sources"]["5"]["branch"], json!("main"));
    assert_indexed_at_a_commit(&status, "5", "main");
    let mut said = Vec::new();
    while let Ok(line) = lines.try_recv() {
        said.push(line.to_json().to_string());
    }
    assert!(
        said.iter()
            .any(|l| l.contains("Ingesting from github source repo")),
        "{said:?}"
    );

    publish(
        &root,
        &[
            ("src/app.py", Some("def hello():\n    return 2\n")),
            ("README.md", None),
            ("docs/guide.md", Some("# guide\n")),
        ],
    );
    let second = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings,
        &ingest::RunOptions::default(),
        &context,
    )
    .await
    .expect("the second run");
    assert_eq!(
        (
            second.documents_processed,
            second.unchanged,
            second.removed_files
        ),
        (2, 0, 1),
        "{second:?}"
    );
    let (graph, revision) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    assert_eq!(revision, 2);
    assert_eq!(file_names(&graph), ["app.py", "guide.md"]);
    assert!(
        graph
            .nodes()
            .any(|(_, n)| n["name"] == json!("hello") && n["type"] == json!("function")),
        "the re-read file's function"
    );
    let hashes = sources::document_versions(&pool, key, "repo")
        .await
        .expect("hashes");
    assert_eq!(
        hashes.keys().collect::<Vec<_>>(),
        ["docs/guide.md", "src/app.py"]
    );
    assert_eq!(
        std::fs::read_dir(root.join("jobs"))
            .map(Iterator::count)
            .ok(),
        Some(0),
        "each run's clone is removed"
    );
    let _ = std::fs::remove_dir_all(&root);
}

// A `full_rebuild` that fails (here: its clone is refused) leaves the
// previous graph readable, as every other failed run does; one that
// completes replaces the graph and every source's state together. MEASURED
// on the standalone stack: deleting the graph up front, a rebuild stopped
// 45 s in left the toolkit with no graph at all.
#[cfg(feature = "loopback-git-http")]
#[tokio::test]
async fn a_failed_full_rebuild_keeps_the_previous_graph() {
    let Some(pool) = database("rebuild").await else {
        return;
    };
    let root = scratch("rebuild");
    repository(&root);
    let port = serve(&root).await;
    let key = GraphKey::new(
        ProjectId::from_test_number(1),
        ToolkitId::from_test_number(10),
    )
    .expect("key");
    let allowed = settings(&root.join("jobs"), "127.0.0.1");
    let (context, _lines, _) = context();
    ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &allowed,
        &ingest::RunOptions::default(),
        &context,
    )
    .await
    .expect("the first run");
    let rebuild = ingest::RunOptions {
        full_rebuild: true,
        ..ingest::RunOptions::default()
    };

    ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings(&root.join("jobs"), "github.com"),
        &rebuild,
        &context,
    )
    .await
    .expect_err("refused");
    let (graph, revision) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("the previous graph survived the failed rebuild");
    assert_eq!(
        (file_names(&graph), revision),
        (vec!["README.md".to_owned(), "app.py".to_owned()], 1)
    );
    assert_eq!(
        sources::document_versions(&pool, key, "repo")
            .await
            .expect("hashes")
            .len(),
        2,
        "the previous file hashes survived too"
    );

    let replaced = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &allowed,
        &rebuild,
        &context,
    )
    .await
    .expect("the rebuild");
    assert_eq!((replaced.documents_processed, replaced.unchanged), (2, 0));
    let (graph, revision) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    assert_eq!(
        (file_names(&graph), revision),
        (vec!["README.md".to_owned(), "app.py".to_owned()], 2)
    );
    let _ = std::fs::remove_dir_all(&root);
}

#[cfg(feature = "loopback-git-http")]
#[tokio::test]
async fn a_refused_clone_is_recorded_and_commits_nothing() {
    let Some(pool) = database("refused").await else {
        return;
    };
    let root = scratch("refused");
    repository(&root);
    let port = serve(&root).await;
    let key = GraphKey::new(
        ProjectId::from_test_number(1),
        ToolkitId::from_test_number(10),
    )
    .expect("key");
    let (context, _lines, _) = context();
    // The allowlist names another host: the clone is refused before any
    // request leaves.
    let refused = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings(&root.join("jobs"), "github.com"),
        &ingest::RunOptions::default(),
        &context,
    )
    .await;
    let error = refused.expect_err("refused");
    assert!(
        error.message.contains("not on the git-host allowlist"),
        "{}",
        error.message
    );
    assert!(store::load(&pool, key).await.expect("load").is_none());
    let status = sources::status_document(&pool, key).await.expect("status");
    assert_eq!(status["sources"]["5"]["status"], json!("error"));
    // A run that never completed read no commit.
    assert!(status["sources"]["5"]["commit_sha"].is_null(), "{status}");
    assert!(status["sources"]["5"]["indexed_at"].is_null(), "{status}");
    assert!(
        status["sources"]["5"]["error_message"]
            .as_str()
            .is_some_and(|m| m.contains("allowlist"))
    );
    let _ = std::fs::remove_dir_all(&root);
}

fn settings_for(root: &Path, allowlist: &str) -> IngestSettings {
    settings(&root.join("jobs"), allowlist)
}

/// The relations the graph holds of a source, and its status row's count.
async fn relation_counts(pool: &PgPool, key: GraphKey, name: &str, id: &str) -> (usize, Value) {
    let (graph, _) = store::load(pool, key)
        .await
        .expect("load")
        .expect("a graph");
    let status = sources::status_document(pool, key).await.expect("status");
    (
        graph.source_counts(name).1,
        status["sources"][id]["relations_count"].clone(),
    )
}

// Two sources that read the same repository and branch (two github
// toolkits): every entity id is the same, so entities merge and relations
// land on the same pairs. MEASURED on the standalone stack: removing the
// second source took 849 of the first source's 1,301 relations with it,
// because a relation kept only its last writer's `source_toolkit`.
#[cfg(feature = "loopback-git-http")]
#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn overlapping_sources_keep_each_other_s_relations() {
    let Some(pool) = database("overlap").await else {
        return;
    };
    let root = scratch("overlap");
    repository(&root);
    publish(
        &root,
        &[(
            "src/models.py",
            Some(
                "from app import hello\n\nclass Base:\n    pass\n\nclass User(Base):\n    def save(self):\n        return hello()\n",
            ),
        )],
    );
    let port = serve(&root).await;
    let key = GraphKey::new(
        ProjectId::from_test_number(1),
        ToolkitId::from_test_number(10),
    )
    .expect("key");
    let settings = settings(&root.join("jobs"), "127.0.0.1");
    let (context, _lines, _) = context();
    let repo = loopback_source(port);
    let mirror = source(&json!({
        "toolkit_id": 6,
        "name": "mirror",
        "github_configuration": {"base_url": format!("http://127.0.0.1:{port}")},
    }));
    let run = |source: Source, options: ingest::RunOptions| {
        let (pool, settings, context) = (pool.clone(), settings.clone(), context.clone());
        async move {
            ingest::run(&pool, key, &source, &settings, &options, &context)
                .await
                .expect("a run")
        }
    };

    run(repo.clone(), ingest::RunOptions::default()).await;
    let (first, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    let (nodes, edges) = (first.node_count(), first.edge_count());
    assert!(edges >= 3, "the fixture has relations: {edges}");
    assert_eq!(first.source_counts("repo"), (nodes, edges));

    run(mirror.clone(), ingest::RunOptions::default()).await;
    let (both, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    assert_eq!(
        (both.node_count(), both.edge_count()),
        (nodes, edges),
        "merged"
    );
    assert_eq!(both.source_counts("mirror"), (nodes, edges));
    assert_eq!(
        both.source_counts("repo"),
        (nodes, edges),
        "the second source's run did not take the first's relations"
    );
    assert_eq!(
        relation_counts(&pool, key, "repo", "5").await,
        (edges, json!(edges)),
        "the first source's status still agrees with the graph"
    );

    // An incremental run of ONE source re-reads a changed file: it
    // withdraws only its own contributions from that file.
    publish(
        &root,
        &[("src/app.py", Some("def hello():\n    return 2\n"))],
    );
    let again = run(repo.clone(), ingest::RunOptions::default()).await;
    assert_eq!((again.documents_processed, again.unchanged), (1, 2));
    let (after, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    assert_eq!(after.edge_count(), edges);
    assert_eq!(
        after.source_counts("mirror"),
        (nodes, edges),
        "the other source's relations from the re-read file stayed"
    );

    // remove_source_entities, as native.rs commits it.
    let mut graph = after;
    assert_eq!(graph.remove_source("mirror"), 0, "repo cites every entity");
    sources::remove(&pool, key, &graph, "6", "mirror")
        .await
        .expect("remove");
    let (left, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    assert_eq!(
        (left.node_count(), left.edge_count()),
        (nodes, edges),
        "removing the second source kept the first's relations"
    );
    assert!(
        left.edges()
            .all(|(_, _, e)| e["source_toolkit"] == json!("repo") && e.get("provenance").is_none()),
        "every relation is the first source's alone"
    );
    assert_eq!(left.source_counts("mirror"), (0, 0));
    assert_eq!(
        relation_counts(&pool, key, "repo", "5").await,
        (edges, json!(edges))
    );
    let status = sources::status_document(&pool, key).await.expect("status");
    assert!(status["sources"].get("6").is_none());

    // A full rebuild is scoped to its source: it forgets what that source
    // said and reads it again; the other source keeps its entities,
    // relations, documents and status. Here the rebuilt source no longer
    // has src/models.py; the mirror (not re-read) still says it.
    run(mirror.clone(), ingest::RunOptions::default()).await;
    publish(&root, &[("src/models.py", None)]);
    let fresh = ingest::RunOptions {
        full_rebuild: true,
        ..ingest::RunOptions::default()
    };
    // A refused rebuild commits nothing: both sources stay as they were.
    let refused = ingest::run(
        &pool,
        key,
        &repo,
        &settings_for(&root, "github.com"),
        &fresh,
        &context,
    )
    .await;
    assert!(refused.is_err());
    let (kept, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    assert_eq!(kept.source_counts("repo"), (nodes, edges));
    assert_eq!(kept.source_counts("mirror"), (nodes, edges));

    let rebuilt_run = run(repo.clone(), fresh).await;
    assert_eq!(
        (rebuilt_run.documents_processed, rebuilt_run.unchanged),
        (2, 0),
        "every document read again"
    );
    let (rebuilt, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    assert_eq!(
        (rebuilt.node_count(), rebuilt.edge_count()),
        (nodes, edges),
        "the mirror still says src/models.py"
    );
    assert_eq!(
        rebuilt.source_counts("mirror"),
        (nodes, edges),
        "the other source is untouched"
    );
    let (repo_entities, repo_relations) = rebuilt.source_counts("repo");
    assert!(
        repo_entities < nodes && repo_relations < edges,
        "the rebuilt source no longer cites src/models.py: {repo_entities}/{repo_relations}"
    );
    assert_eq!(
        relation_counts(&pool, key, "repo", "5").await,
        (repo_relations, json!(repo_relations))
    );
    assert_eq!(
        relation_counts(&pool, key, "mirror", "6").await,
        (edges, json!(edges))
    );
    assert_eq!(
        sources::document_versions(&pool, key, "mirror")
            .await
            .expect("hashes")
            .len(),
        3
    );
    assert_eq!(
        sources::document_versions(&pool, key, "repo")
            .await
            .expect("hashes")
            .len(),
        2
    );
    let _ = std::fs::remove_dir_all(&root);
}

#[tokio::test]
async fn one_ingestion_per_graph_at_a_time() {
    let Some(pool) = database("lease").await else {
        return;
    };
    let key = GraphKey::new(
        ProjectId::from_test_number(1),
        ToolkitId::from_test_number(10),
    )
    .expect("key");
    let held = sources::lease(&pool, key)
        .await
        .expect("lease")
        .expect("taken");
    assert!(
        sources::lease(&pool, key).await.expect("lease").is_none(),
        "held"
    );
    assert!(
        sources::lease(
            &pool,
            GraphKey::new(
                ProjectId::from_test_number(1),
                ToolkitId::from_test_number(11)
            )
            .expect("key")
        )
        .await
        .expect("lease")
        .is_some(),
        "another graph is free"
    );
    drop(held);
    // The dropped lease's connection closes asynchronously.
    let mut retaken = None;
    for _ in 0..50 {
        retaken = sources::lease(&pool, key).await.expect("lease");
        if retaken.is_some() {
            break;
        }
        tokio::time::sleep(std::time::Duration::from_millis(20)).await;
    }
    assert!(retaken.is_some(), "released when dropped");
}

/// Issue 3921: a run killed mid-way (its pod deleted) never writes its
/// `error`, so its source stays `in_progress`. The status tools call such a
/// row running only while the graph's lease is held, and never take the
/// lease to find out.
#[tokio::test]
async fn an_in_progress_row_without_its_lease_reads_as_interrupted() {
    let Some(pool) = database("stale_run").await else {
        return;
    };
    let key = GraphKey::new(
        ProjectId::from_test_number(3),
        ToolkitId::from_test_number(30),
    )
    .expect("key");
    let status = sources::SourceStatus {
        toolkit_id: "5".to_owned(),
        toolkit_name: "repo".to_owned(),
        toolkit_type: "github".to_owned(),
        branch: Some("main".to_owned()),
    };
    let source = |document: &Value| document["sources"]["5"].clone();

    // A live run: the lease is held, so the row is running.
    let run = sources::lease(&pool, key)
        .await
        .expect("lease")
        .expect("free");
    sources::start(&pool, key, &status).await.expect("start");
    // The run has written its live progress (#3924) before it dies.
    let written = sources::progress(
        &pool,
        key,
        "5",
        "Extracting entities: 12/40 files",
        &json!({"phase": "extract", "files_done": 12, "files_total": 40}),
    )
    .await
    .expect("progress");
    assert!(written);
    assert!(sources::lease_held(&pool, key).await.expect("held"));
    let live = sources::live_status_document(&pool, key)
        .await
        .expect("status");
    assert_eq!(source(&live)["status"], json!("in_progress"), "{live}");
    // Looking did not take the lease: another graph's lease is not seen as
    // this one's, and this one is still refused to a second run.
    assert!(
        !sources::lease_held(
            &pool,
            GraphKey::new(
                ProjectId::from_test_number(3),
                ToolkitId::from_test_number(31)
            )
            .expect("key")
        )
        .await
        .expect("held")
    );
    assert!(sources::lease(&pool, key).await.expect("lease").is_none());

    // The run dies without reaching `fail`: its lease goes with its
    // connection, its row stays `in_progress`.
    run.release().await.expect("release");
    assert!(!sources::lease_held(&pool, key).await.expect("held"));
    let stored = sources::status_document(&pool, key).await.expect("status");
    assert_eq!(source(&stored)["status"], json!("in_progress"));
    let interrupted = sources::live_status_document(&pool, key)
        .await
        .expect("status");
    let row = source(&interrupted);
    assert_eq!(row["status"], json!("error"), "{interrupted}");
    assert!(
        row["error_message"]
            .as_str()
            .is_some_and(|m| m.starts_with("Interrupted: ")),
        "{row}"
    );
    assert_eq!(row["progress_message"], Value::Null);
    // A dead run's progress is not answered as live progress; the message
    // says where it was when last heard from.
    assert_eq!(row["progress"], Value::Null, "{row}");
    assert_ne!(source(&stored)["progress"], Value::Null, "{stored}");
    assert!(
        row["error_message"]
            .as_str()
            .is_some_and(|m| m
                .contains("UTC (Extracting entities: 12/40 files). Nothing it read was committed")),
        "{row}"
    );
    assert_eq!(row["started_at"], source(&stored)["started_at"]);
    // Reading wrote nothing, and the lease is free for the next run, which
    // makes the row its own again.
    assert_eq!(
        source(&sources::status_document(&pool, key).await.expect("status"))["status"],
        json!("in_progress")
    );
    // Another source left `in_progress` by an earlier interrupted run.
    let other = sources::SourceStatus {
        toolkit_id: "6".to_owned(),
        ..status.clone()
    };
    sources::start(&pool, key, &other).await.expect("start");
    let next = sources::lease(&pool, key)
        .await
        .expect("lease")
        .expect("a free lease");
    sources::start(&pool, key, &status).await.expect("start");
    let running = sources::live_status_document(&pool, key)
        .await
        .expect("status");
    assert_eq!(source(&running)["status"], json!("in_progress"));
    // The lease is per graph: one run is live, the newest; the older
    // `in_progress` row of another source is not the current run.
    assert_eq!(
        running["sources"]["6"]["status"],
        json!("error"),
        "{running}"
    );
    next.release().await.expect("release");
}

fn by_name(graph: &Graph, name: &str, kind: &str) -> String {
    let found = graph
        .nodes()
        .find(|(_, n)| n["name"] == json!(name) && n["type"] == json!(kind));
    match found {
        Some((id, _)) => id.to_owned(),
        None => panic!(
            "no {kind} {name}: {:?}",
            graph
                .nodes()
                .map(|(_, n)| (n["name"].clone(), n["type"].clone()))
                .collect::<Vec<_>>()
        ),
    }
}

fn edge(graph: &Graph, source: &str, target: &str) -> Option<serde_json::Map<String, Value>> {
    graph
        .edges()
        .find(|(s, t, _)| *s == source && *t == target)
        .map(|(_, _, e)| e.clone())
}

#[test]
fn code_files_add_their_symbols_and_relations() {
    let root = scratch("parse");
    write(
        &root,
        "src/users.py",
        b"from src.util import helper\n\nclass Users:\n    \"\"\"The user registry.\"\"\"\n    def create(self, name):\n        local = name\n        return helper(local)\n",
    );
    write(&root, "src/util.py", b"def helper(x):\n    return x\n");
    write(
        &root,
        "cmd/main.go",
        b"package main\n\nfunc Run() int {\n\treturn 1\n}\n",
    );
    write(
        &root,
        "app/Order.kt",
        b"package app\n\ndata class Order(val id: String)\n",
    );
    write(
        &root,
        "ios/Cart.swift",
        b"import Foundation\n\nstruct Cart {\n    var items: [String]\n}\n",
    );
    write(&root, "README.md", b"# demo\n");
    let (context, _lines, _) = context();
    let mut graph = Graph::new();
    let outcome = ingest_tree(
        &mut graph,
        &source(&json!({})),
        &root,
        &BTreeMap::new(),
        &context,
    )
    .expect("ingests");
    assert_eq!(outcome.documents_processed, 6);
    // The Kotlin and Swift ports of the Python regex parsers.
    for (name, file) in [("Order", "app/Order.kt"), ("Cart", "ios/Cart.swift")] {
        assert!(
            graph
                .nodes()
                .any(|(_, n)| n["name"] == json!(name)
                    && n["citations"][0]["file_path"] == json!(file)),
            "{name} from {file}"
        );
    }
    assert!(
        outcome.parse_errors.is_empty(),
        "{:?}",
        outcome.parse_errors
    );

    let users = by_name(&graph, "Users", "class");
    let create = by_name(&graph, "create", "method");
    let helper = by_name(&graph, "helper", "function");
    let run = by_name(&graph, "Run", "function");
    let users_file = by_name(&graph, "users.py", "source_file");
    assert!(
        graph
            .nodes()
            .all(|(_, n)| n["name"] != json!("name") && n["name"] != json!("local")),
        "no parameter or local entities"
    );
    let users_node = graph.node(&users).expect("Users");
    assert_eq!(users_node["layer"], json!("code"));
    assert_eq!(users_node["description"], json!("The user registry."));
    assert_eq!(users_node["citations"][0]["line_start"], json!(3));
    assert!(graph.node(&run).is_some());

    let contains = edge(&graph, &users, &create).expect("class contains its method");
    assert_eq!(contains["relation_type"], json!("contains"));
    let calls = edge(&graph, &create, &helper).expect("the cross-file call resolved by name");
    assert_eq!(
        calls["relation_type"],
        json!("calls"),
        "not replaced by `references`"
    );
    assert_eq!(calls["discovered_in_file"], json!("src/users.py"));
    assert_eq!(calls["source"], json!("parser"));
    let file_edge = edge(&graph, &users_file, &users).expect("the file contains its class");
    assert_eq!(file_edge["relation_type"], json!("contains"));
    let file_node = graph.node(&users_file).expect("the file node");
    assert!(file_node["entity_count"].as_u64().is_some_and(|n| n >= 2));
    assert!(
        file_node["code_entity_count"]
            .as_u64()
            .is_some_and(|n| n >= 2)
    );

    // The file changes: its symbols and edges go and come back; the helper
    // another file declares stays.
    write(&root, "src/users.py", b"class Accounts:\n    pass\n");
    let hashes = outcome.hashes.clone();
    ingest_tree(&mut graph, &source(&json!({})), &root, &hashes, &context).expect("re-ingests");
    assert!(
        graph.nodes().all(|(_, n)| n["name"] != json!("Users")),
        "the old class went"
    );
    by_name(&graph, "Accounts", "class");
    by_name(&graph, "helper", "function");
    assert!(edge(&graph, &create, &helper).is_none());
    let _ = std::fs::remove_dir_all(&root);
}

// ---------------------------------------------------------------------------
// With a model: a mock OpenAI-compatible gateway behind the real client
// ---------------------------------------------------------------------------

/// `/chat/completions` answering by prompt kind, as a model would.
async fn gateway(
    axum::extract::State(calls): axum::extract::State<
        std::sync::Arc<std::sync::atomic::AtomicUsize>,
    >,
    axum::Json(body): axum::Json<Value>,
) -> axum::Json<Value> {
    calls.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
    let prompt = body["messages"][0]["content"]
        .as_str()
        .unwrap_or_default()
        .to_owned();
    assert_eq!(
        body["temperature"],
        json!(0.0),
        "the extractors sample deterministically"
    );
    let answer = if prompt.starts_with("Extract semantic entities") {
        if prompt.contains("Refund policy") {
            r#"[{"id": "r", "type": "Business Rules", "name": "Refund window", "line_start": 3, "line_end": 9,
                 "properties": {"description": "Refunds within 30 days"}},
                {"id": "s", "type": "service", "name": "Billing Service", "line_start": 10, "line_end": 14,
                 "properties": {"description": "Issues refunds"}}]"#
        } else {
            "[]"
        }
    } else if prompt.starts_with("Extract SEMANTIC relationships") {
        r#"[{"source_id": "Billing Service", "relation_type": "implements", "target_id": "Refund window", "confidence": 0.9},
            {"source_id": "Billing Service", "relation_type": "related_to", "target_id": "Billing Service", "confidence": 0.9}]"#
    } else if prompt.starts_with("Extract factual information") {
        r#"[{"fact_type": "decision", "title": "Refunds go through Billing", "line_start": 2, "line_end": 4, "confidence": 0.8}]"#
    } else {
        "[]"
    };
    axum::Json(json!({
        "id": "x", "object": "chat.completion", "model": "m",
        "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": answer}}],
        "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}
    }))
}

#[cfg(feature = "loopback-git-http")]
#[tokio::test]
async fn a_source_with_a_model_gets_entities_facts_and_relations() {
    use elitea_inventory_engine::extract::gateway_model;
    use elitea_inventory_engine::ingest::ModelOptions;
    use elitea_model_client::chat::ChatClient;
    use elitea_model_client::settings::ModelSettings;
    use elitea_model_client::transport::{Transport, TransportSettings};

    let Some(pool) = database("model").await else {
        return;
    };
    let root = scratch("model");
    repository(&root);
    let policy = format!(
        "# Refund policy\n\nRefunds are accepted within 30 days.\n{}\n## Billing Service\n\nThe Billing Service issues every refund.\n",
        "Customers ask support for a refund and support files it.\n".repeat(20)
    );
    publish(&root, &[("docs/refunds.md", Some(policy.as_str()))]);
    let port = serve(&root).await;

    let calls = std::sync::Arc::new(std::sync::atomic::AtomicUsize::new(0));
    let app = axum::Router::new()
        .route("/v1/chat/completions", axum::routing::post(gateway))
        .with_state(std::sync::Arc::clone(&calls));
    // The engine's model calls are elitea.llm.v1.ModelService; the fake
    // answers them through these handlers.
    let app = elitea_model_rpc::testing::with_model_service(app, "/v1");
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let model_port = listener.local_addr().expect("addr").port();
    tokio::spawn(async move { axum::serve(listener, app).await.expect("serve") });
    let settings_value = json!({
        "api_base": format!("http://127.0.0.1:{model_port}/v1"),
        "api_key": "k",
        "model_name": "m",
        "streaming": false,
    });
    let model_settings = ModelSettings::from_llm_settings(&settings_value).expect("llm settings");
    let transport = Transport::new(&TransportSettings::default()).expect("transport");
    let (context, _lines, stop) = context();
    let model = gateway_model(ChatClient::new(transport, model_settings), stop);
    let options = ingest::RunOptions {
        model: Some(ModelOptions::new(model)),
        ..ingest::RunOptions::default()
    };

    let key = GraphKey::new(
        ProjectId::from_test_number(1),
        ToolkitId::from_test_number(10),
    )
    .expect("key");
    let outcome = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings(&root.join("jobs"), "127.0.0.1"),
        &options,
        &context,
    )
    .await
    .expect("the run");
    assert!(calls.load(std::sync::atomic::Ordering::SeqCst) >= 3);
    assert_eq!(
        outcome.model_skipped, 2,
        "README and app.py are small: {outcome:?}"
    );
    let (graph, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    let rule = by_name(&graph, "Refund window", "rule");
    let service = by_name(&graph, "Billing Service", "service");
    let fact = by_name(&graph, "Refunds go through Billing", "fact");
    let rule_node = graph.node(&rule).expect("rule");
    assert!(
        rule_node.get("layer").is_none(),
        "`rule` is in no layer of LAYER_TYPE_MAPPING"
    );
    assert_eq!(
        rule_node["citations"][0]["file_path"],
        json!("docs/refunds.md")
    );
    assert_eq!(
        rule_node["properties"]["description"],
        json!("Refunds within 30 days")
    );
    assert_eq!(
        graph.node(&fact).expect("fact")["fact_type"],
        json!("decision")
    );
    let implements = edge(&graph, &service, &rule).expect("the model's relation");
    assert_eq!(implements["relation_type"], json!("implements"));
    assert_eq!(implements["source"], json!("llm"));
    assert_eq!(implements["discovered_in_file"], json!("docs/refunds.md"));
    assert!(
        edge(&graph, &service, &service).is_none(),
        "the quality pass removes self-loops"
    );
    let file = by_name(&graph, "refunds.md", "document_file");
    assert!(
        edge(&graph, &file, &rule).is_some(),
        "the file contains what the model found"
    );
    assert_eq!(graph.node(&file).expect("file")["fact_count"], json!(1));
    let _ = std::fs::remove_dir_all(&root);
}

/// A model for the #3925 runs: `fail` decides, per prompt, the error a
/// call gets instead of an answer; every call is counted.
fn scripted_model(
    calls: std::sync::Arc<std::sync::atomic::AtomicUsize>,
    fail: impl Fn(&str) -> Option<elitea_engine_core::errors::EngineError> + Send + Sync + 'static,
) -> elitea_inventory_engine::extract::Model {
    let fail = std::sync::Arc::new(fail);
    elitea_inventory_engine::extract::Model::new(move |prompt: String| {
        calls.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
        let refused = fail(&prompt);
        Box::pin(async move {
            match refused {
                Some(error) => Err(error),
                None => Ok("[]".to_owned()),
            }
        })
    })
}

/// A model that finds two entities in the refund policy (so the relation
/// step reads it) and answers every relation prompt with `relation`.
fn two_entity_model(
    relation: impl Fn() -> Result<String, elitea_engine_core::errors::EngineError>
    + Send
    + Sync
    + 'static,
) -> elitea_inventory_engine::extract::Model {
    let relation = std::sync::Arc::new(relation);
    elitea_inventory_engine::extract::Model::new(move |prompt: String| {
        let answer = if prompt.starts_with("Extract SEMANTIC relationships") {
            relation()
        } else if prompt.starts_with("Extract semantic entities")
            && prompt.contains("Refund policy")
        {
            Ok(r#"[{"type": "Business Rules", "name": "Refund window", "line_start": 3, "line_end": 9},
                   {"type": "service", "name": "Billing Service", "line_start": 4, "line_end": 9}]"#
                .to_owned())
        } else {
            Ok("[]".to_owned())
        };
        Box::pin(async move { answer })
    })
}

fn quick_model_options(model: elitea_inventory_engine::extract::Model) -> ingest::RunOptions {
    let mut options = ingest::ModelOptions::new(model);
    options.tuning.retry_unit = std::time::Duration::ZERO;
    ingest::RunOptions {
        model: Some(options),
        ..ingest::RunOptions::default()
    }
}

fn refund_policy() -> String {
    format!(
        "# Refund policy\n\nRefunds are accepted within 30 days.\n{}",
        "Customers ask support for a refund and support files it.\n".repeat(20)
    )
}

// #3925: a file whose model extraction failed in part was recorded with its
// version, so every later run skipped it as unchanged. It is recorded as
// incomplete, the run and the status row say so, and the next run reads it
// again.
#[cfg(feature = "loopback-git-http")]
#[tokio::test]
async fn a_file_the_model_failed_on_is_read_again_by_the_next_run() {
    use elitea_engine_core::errors::{EngineError, ErrorType};
    let Some(pool) = database("incomplete").await else {
        return;
    };
    let root = scratch("incomplete");
    repository(&root);
    publish(
        &root,
        &[("docs/refunds.md", Some(refund_policy().as_str()))],
    );
    let port = serve(&root).await;
    let key = GraphKey::new(
        ProjectId::from_test_number(1),
        ToolkitId::from_test_number(10),
    )
    .expect("key");
    let settings = settings(&root.join("jobs"), "127.0.0.1");
    let (context, _lines, _) = context();
    let calls = std::sync::Arc::new(std::sync::atomic::AtomicUsize::new(0));

    let flaky = scripted_model(std::sync::Arc::clone(&calls), |prompt| {
        prompt.starts_with("Extract semantic entities").then(|| {
            EngineError::new(
                ErrorType::Runtime,
                "Chat completion inference failed: HTTP 502 for model 'm' after 3 attempts",
            )
        })
    });
    let first = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings,
        &quick_model_options(flaky),
        &context,
    )
    .await
    .expect("a failed chunk does not fail the run");
    assert_eq!(first.failed_model_files, 1, "{first:?}");
    assert!(first.failed_model_chunks >= 1, "{first:?}");
    let versions = sources::document_versions(&pool, key, "repo")
        .await
        .expect("versions");
    assert_eq!(versions["docs/refunds.md"], ingest::INCOMPLETE_VERSION);
    assert_ne!(versions["README.md"], ingest::INCOMPLETE_VERSION);
    let status = sources::status_document(&pool, key).await.expect("status");
    assert_eq!(status["sources"]["5"]["status"], json!("completed"));
    let warning = status["sources"]["5"]["error_message"]
        .as_str()
        .unwrap_or_default();
    assert!(
        warning.starts_with("Completed with 1 file failed"),
        "{status}"
    );

    // Nothing changed in the repository: only the incomplete file is read.
    let healthy = scripted_model(std::sync::Arc::clone(&calls), |_| None);
    let second = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings,
        &quick_model_options(healthy),
        &context,
    )
    .await
    .expect("the second run");
    assert_eq!(
        (second.documents_processed, second.failed_model_files),
        (1, 0),
        "{second:?}"
    );
    let versions = sources::document_versions(&pool, key, "repo")
        .await
        .expect("versions");
    assert_ne!(versions["docs/refunds.md"], ingest::INCOMPLETE_VERSION);
    let status = sources::status_document(&pool, key).await.expect("status");
    assert_eq!(status["sources"]["5"]["error_message"], Value::Null);
    let _ = std::fs::remove_dir_all(&root);
}

// #3925: a spent budget was retried like any error, for every chunk of
// every file, and the files were recorded half-empty. The run now stops at
// the first refusal, saves nothing and says why.
#[cfg(feature = "loopback-git-http")]
#[tokio::test]
async fn a_spent_budget_stops_the_run_at_once() {
    use elitea_engine_core::errors::{EngineError, ErrorType};
    let Some(pool) = database("budget").await else {
        return;
    };
    let root = scratch("budget");
    repository(&root);
    publish(
        &root,
        &[("docs/refunds.md", Some(refund_policy().as_str()))],
    );
    let port = serve(&root).await;
    let key = GraphKey::new(
        ProjectId::from_test_number(1),
        ToolkitId::from_test_number(10),
    )
    .expect("key");
    let (context, _lines, _) = context();
    let calls = std::sync::Arc::new(std::sync::atomic::AtomicUsize::new(0));
    let spent = scripted_model(std::sync::Arc::clone(&calls), |_| {
        Some(EngineError::new(
            ErrorType::Value,
            "The project model budget is exhausted: HTTP 402 for model 'm': spent",
        ))
    });
    let error = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings(&root.join("jobs"), "127.0.0.1"),
        &quick_model_options(spent),
        &context,
    )
    .await
    .expect_err("a spent budget fails the run");
    assert!(
        error
            .message
            .starts_with("Ingestion stopped: the project's LLM budget is exhausted"),
        "{}",
        error.message
    );
    let chunks =
        elitea_inventory_engine::extract::chunk::chunks("docs/refunds.md", &refund_policy()).len();
    assert!(
        calls.load(std::sync::atomic::Ordering::SeqCst) <= chunks + 1,
        "no call was retried: one entity call per chunk and one fact call at most"
    );
    let status = sources::status_document(&pool, key).await.expect("status");
    assert_eq!(status["sources"]["5"]["status"], json!("error"));
    assert!(
        status["sources"]["5"]["error_message"]
            .as_str()
            .is_some_and(|m| m.contains("the project's LLM budget is exhausted")),
        "{status}"
    );
    assert!(
        sources::document_versions(&pool, key, "repo")
            .await
            .expect("versions")
            .is_empty(),
        "nothing was saved"
    );
    let _ = std::fs::remove_dir_all(&root);
}

// #3925 review: a refusal after every file was read (here: in the relation
// step) used to throw the whole run away. What the run read is committed;
// the files whose relations were not read are recorded as incomplete; the
// run still fails, saying what was kept. A relation step that fails for a
// passing reason marks its file incomplete the same way.
#[cfg(feature = "loopback-git-http")]
#[tokio::test]
async fn a_refusal_after_the_files_are_read_keeps_what_was_read() {
    use elitea_engine_core::errors::{EngineError, ErrorType};
    let Some(pool) = database("late_refusal").await else {
        return;
    };
    let root = scratch("late_refusal");
    repository(&root);
    publish(
        &root,
        &[("docs/refunds.md", Some(refund_policy().as_str()))],
    );
    let port = serve(&root).await;
    let key = GraphKey::new(
        ProjectId::from_test_number(1),
        ToolkitId::from_test_number(10),
    )
    .expect("key");
    let settings = settings(&root.join("jobs"), "127.0.0.1");
    let (context, _lines, _) = context();

    let refused = two_entity_model(|| {
        Err(EngineError::new(
            ErrorType::Value,
            "The project model budget is exhausted: HTTP 402 for model 'm': spent",
        ))
    });
    let error = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings,
        &quick_model_options(refused),
        &context,
    )
    .await
    .expect_err("the refusal still fails the run");
    assert!(
        error
            .message
            .contains("the project's LLM budget is exhausted")
            && error.message.contains("The files this run read were saved"),
        "{}",
        error.message
    );
    let (graph, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("the read files were committed");
    assert!(
        graph
            .nodes()
            .any(|(_, n)| n["name"] == json!("Billing Service")),
        "the model's entities are kept"
    );
    let versions = sources::document_versions(&pool, key, "repo")
        .await
        .expect("versions");
    assert_eq!(versions["docs/refunds.md"], ingest::INCOMPLETE_VERSION);
    assert_ne!(versions["README.md"], ingest::INCOMPLETE_VERSION);
    let status = sources::status_document(&pool, key).await.expect("status");
    assert_eq!(status["sources"]["5"]["status"], json!("error"));

    // A passing failure of the relation step: completed, file incomplete.
    publish(
        &root,
        &[(
            "docs/refunds.md",
            Some(format!("{}\nMore.\n", refund_policy()).as_str()),
        )],
    );
    let flaky = two_entity_model(|| {
        Err(EngineError::new(
            ErrorType::Runtime,
            "Chat completion request for model 'm' hit a timeout after 120 s",
        ))
    });
    let outcome = ingest::run(
        &pool,
        key,
        &loopback_source(port),
        &settings,
        &quick_model_options(flaky),
        &context,
    )
    .await
    .expect("a passing relation failure completes the run");
    assert_eq!(outcome.failed_model_files, 1, "{outcome:?}");
    let versions = sources::document_versions(&pool, key, "repo")
        .await
        .expect("versions");
    assert_eq!(versions["docs/refunds.md"], ingest::INCOMPLETE_VERSION);
    let status = sources::status_document(&pool, key).await.expect("status");
    assert_eq!(status["sources"]["5"]["status"], json!("completed"));
    assert!(
        status["sources"]["5"]["error_message"]
            .as_str()
            .is_some_and(|m| m.starts_with("Completed with 1 file failed")),
        "{status}"
    );
    let _ = std::fs::remove_dir_all(&root);
}

/// Documents that are not text (ADR-0028 D4): an RTF and an e-mail in the
/// tree are extracted and cited like any file; an image is still skipped.
#[cfg(feature = "documents")]
#[test]
fn documents_in_a_tree_are_extracted() {
    let root = scratch("documents");
    write(
        &root,
        "policies/refunds.rtf",
        br"{\rtf1\ansi{\fonttbl\f0\fswiss Helvetica;}\f0\pard Refunds are accepted within thirty days.\par}",
    );
    write(
        &root,
        "mail/decision.eml",
        b"From: cfo@example.com\r\nSubject: Refund approvals\r\nContent-Type: text/plain\r\n\r\nBilling approves every refund.\r\n",
    );
    write(&root, "logo.png", b"\x89PNG\r\n\x1a\n");
    let (context, _lines, _) = context();
    let mut graph = Graph::new();
    let outcome = ingest_tree(
        &mut graph,
        &source(&json!({})),
        &root,
        &BTreeMap::new(),
        &context,
    )
    .expect("ingests");
    assert_eq!(outcome.documents_processed, 2, "{outcome:?}");
    assert_eq!(outcome.skipped_unsupported, 1, "the image");
    assert_eq!(
        outcome.documents["policies/refunds.rtf"].mime,
        "application/rtf"
    );
    let rtf = graph
        .node(&entity_id(
            "file",
            "policies/refunds.rtf",
            Some("policies/refunds.rtf"),
        ))
        .expect("the document's node");
    assert_eq!(
        rtf["citations"][0]["doc_id"],
        json!("repo://policies/refunds.rtf")
    );
    assert!(rtf["line_count"].as_u64().is_some_and(|n| n >= 1));
    assert!(
        graph
            .node(&entity_id(
                "file",
                "mail/decision.eml",
                Some("mail/decision.eml")
            ))
            .is_some()
    );
    let _ = std::fs::remove_dir_all(&root);
}

/// A fake GitHub API for a GitHub App source: the installation lookup and
/// the mint (#3886). The token is a made-up canary.
#[cfg(feature = "loopback-git-http")]
mod github_app {
    use async_trait::async_trait;
    use elitea_connectors::transport::{
        HeaderMap, Request, Response, StatusCode, Transport, TransportError,
    };
    use serde_json::json;
    use std::sync::Mutex;

    pub const CANARY: &str = "ghs_inventory-canary-3886-e2e";
    /// `Basic base64("x-access-token:" + CANARY)`.
    pub const CANARY_HEADER: &str =
        "Basic eC1hY2Nlc3MtdG9rZW46Z2hzX2ludmVudG9yeS1jYW5hcnktMzg4Ni1lMmU=";
    /// The connectors' own throwaway test key (`app_token/tests.rs`).
    pub const KEY_BODY: &str = "MIIEvgIBADANBgkqhkiG9w0BAQEFAASCBKgwggSkAgEAAoIBAQDIp4UApaJQ247TbIW43Pg8S+GVMRT6qsdhbg6iSSL6a3qwH4VYLIFcw73rXtRnYrxTasyqi3JwWwDO8xay7FCPuWlyQbnjQjhBnMz3M57riwYhR69PWTL2E9m8CucL9tVtRDLoPhN2dYdTG/qd1WUxdBJEvnXovJImufpEtLihATWNfou3XQxySk8R7Od3diY/rv55YS6x1xZG536JgoZr4UAOr8NYDTE5tBqqc4AYc3LyLjW9VbKISWFlyIHtFU1YESRcUtVswJ1JFtTypQvPWuCiY39M+mv52q/BE9uoODtt19pt2Nsi2FEKjTEVmDMIkJoaAzJReqVeiW4VQkmzAgMBAAECggEAI6TukZDa5rY6BwDOOGq4hi2Moy4W5fiUdpBQdS+80PNq1gKjc2hkipATGs67uKnnfoIIXXtsFt1zpU+1ho9IOF/dhXh7hw1qZO1v07IN1xXZPuw3DkdwMBqSoT7mkE+G1mQ5DtyIJJD4OyFLQeJ4mXJfFGspEvD8nXiIJtBbw+3cMzbUJRYwTWfTxIHfkq7uuXUs1zn3hGm1Ku3WIQo/e3+y1eiecSTqJqrGGWLtZjB6689c59RI0leT6jM4tizOIQ3BkUXAetn/HRFbKZRcNFhh0e7+G6QIVTFX/wXHbLZsJWkPzHxNX2USoWqgpnmgiGZSGTbAt/CJ492NeX0K8QKBgQD4W6jcKVAjlu6SKrhVlhO8RdjYs4IC+Mi4/1eyhvCtgtPhrHxWb/5zHPrlYZrt3E5rdhvcshNkcOM9cS1MxwPCnJshs+eWnjXwkl+tWy3ceroc21xAhu9XHrPqNLuyX04YHV/B0Rg23aC+/C8aQmikq30yeLxFpTiz0jQdSDgnFwKBgQDO1BfuiMQBoDRDYfUx3NfwJXcw5AX81U625OU5aOZc5WBC3I/F4W5S5r3D3CbsiunD+JGxxEuR+xFjSinxQkT9hQ/Vjp5PX53wJ1WmGQmM/VyBlSN6htfCR/Y8ra9nuUiV1qphlTrckdy1wY2VreK/RG3QZcFRlrlv+mFWGXaTxQKBgQC/yYCHq3uQUDChPU4mAYPyAvomtdBzXQ0cF0rwuVXIl9vpTNqjoU6cNEfntM0AW/1O7OEtN3LUQHyq6Ogzfwf/VBJUH2p6nGhJA6/Q3jV3Kmrod9kwl0LiQvpqpRhA8WoMIzrcIA0T6WgFtBbnr1rBtxAyVpwFKEa2TmAiMK/0NwKBgDW7gCQmP9W0Sx+eWVcE6symzxpSgwO2XubA/JQ3nnFP3fxA1NExybmb3Hz/utUFGcohz6gBOSjJszC6Wb8l2kqKwRxYGuTAEIYNkgC+zG5mfBvmJPt2AKOmkmAdN06ZIjRbOpRzcoFPG6nUiPXz4M6T9nuHk/ugTri6sYLuxpGJAoGBALI0mlazlyncjdZYq8GNnN8HaQu6uMahky1cgJjnN5LSq8jC03gEhHwyPlFSmjKVXD0En2YyQC5dEZAtFde76EJMAqtU3ZbEDADY/0H1ajcguEPUXBtey/xQ2y5tWgsXtaF0PeIfamGlgC2pAnH72m5MbRKuM5IiUql/qXNlOreq";

    #[derive(Default)]
    pub struct FakeGitHub {
        pub seen: Mutex<Vec<String>>,
    }

    #[async_trait]
    impl Transport for FakeGitHub {
        async fn execute(&self, request: Request) -> Result<Response, TransportError> {
            let path = request.url().path().to_owned();
            self.seen
                .lock()
                .expect("lock")
                .push(format!("{} {path}", request.method()));
            let expires = jiff::Timestamp::now()
                .checked_add(jiff::SignedDuration::from_hours(1))
                .expect("a time")
                .to_string();
            let (status, body) = if path.ends_with("/installation") {
                (StatusCode::OK, json!({"id": 91}))
            } else {
                (
                    StatusCode::CREATED,
                    json!({"token": CANARY, "expires_at": expires}),
                )
            };
            Ok(Response::from_bytes(
                status,
                HeaderMap::new(),
                body.to_string(),
            ))
        }
    }
}

/// The loopback git server behind an `Authorization` gate: every request
/// must carry `expected`, as GitHub requires of a private repository.
#[cfg(feature = "loopback-git-http")]
async fn serve_gated(
    root: &Path,
    expected: &'static str,
) -> (u16, std::sync::Arc<std::sync::Mutex<Vec<String>>>) {
    use std::sync::{Arc, Mutex};
    type Gate = (PathBuf, &'static str, Arc<Mutex<Vec<String>>>);
    async fn gated(State((root, expected, seen)): State<Gate>, request: Request) -> Response {
        let presented = request
            .headers()
            .get("authorization")
            .and_then(|v| v.to_str().ok())
            .unwrap_or_default()
            .to_owned();
        let admitted = presented == expected;
        seen.lock().expect("lock").push(presented);
        if !admitted {
            let mut refused = Response::new(Body::empty());
            *refused.status_mut() = StatusCode::UNAUTHORIZED;
            refused.headers_mut().insert(
                "www-authenticate",
                HeaderValue::from_static("Basic realm=\"git\""),
            );
            return refused;
        }
        handle(State(root), request).await
    }
    let seen = Arc::new(Mutex::new(Vec::new()));
    let app = axum::Router::new().fallback(gated).with_state((
        root.join("served"),
        expected,
        Arc::clone(&seen),
    ));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let port = listener.local_addr().expect("addr").port();
    tokio::spawn(async move { axum::serve(listener, app).await.expect("serve") });
    (port, seen)
}

/// Every file under `dir`, recursively.
#[cfg(feature = "loopback-git-http")]
fn every_file(dir: &Path) -> Vec<PathBuf> {
    let mut files = Vec::new();
    for entry in std::fs::read_dir(dir).expect("read_dir").flatten() {
        let path = entry.path();
        if path.is_dir() {
            files.extend(every_file(&path));
        } else {
            files.push(path);
        }
    }
    files
}

// #3886: a source whose toolkit authenticates as a GitHub App clones with an
// installation token minted for its repository, sent to git as the
// x-access-token Authorization header and never written to disk. The fake
// GitHub API answers at an https base URL (the client refuses plain http);
// the git server is the loopback one, so the minted configuration's base
// URL is pointed at it before the clone.
#[cfg(feature = "loopback-git-http")]
#[tokio::test]
async fn a_github_app_source_clones_with_its_installation_token() {
    use elitea_inventory_engine::ingest::source::github_app::clone_config_over;
    use github_app::{CANARY, CANARY_HEADER, FakeGitHub, KEY_BODY};
    use std::sync::Arc;
    use std::sync::atomic::AtomicBool;

    let root = scratch("github-app");
    repository(&root);
    let (port, seen) = serve_gated(&root, CANARY_HEADER).await;
    let source = source(&json!({
        "name": "app-e2e",
        "repository": "o/r",
        "github_configuration": {
            "base_url": "https://api.github.com",
            "app_id": "4242",
            "app_private_key": format!("-----BEGIN PRIVATE KEY-----\n{KEY_BODY}\n-----END PRIVATE KEY-----"),
        },
    }));
    let repo_config = source.repo_config().expect("an App source maps");
    let github = Arc::new(FakeGitHub::default());
    let config = clone_config_over(
        &source,
        &repo_config,
        &EgressPolicy::parse(Some("github.com")),
        std::time::Duration::from_mins(10),
        github.clone(),
    )
    .await
    .expect("a token is minted");
    assert_eq!(
        *github.seen.lock().expect("lock"),
        [
            "GET /repos/o/r/installation",
            "POST /app/installations/91/access_tokens"
        ]
    );
    let mut loopback = config.repo_config().clone();
    loopback["provider_config"]["base_url"] = json!(format!("http://127.0.0.1:{port}"));

    let jobs = root.join("jobs");
    std::fs::create_dir_all(&jobs).expect("jobs");
    let cloned = elitea_repo_ingest::ingest(
        &loopback,
        &settings(&jobs, "127.0.0.1"),
        &jobs,
        Arc::new(AtomicBool::new(false)),
    )
    .await
    .expect("the clone is admitted by the token");
    assert!(cloned.path.join("src/app.py").is_file());
    let presented = seen.lock().expect("lock").clone();
    assert_ne!(presented, Vec::<String>::new());
    assert!(
        presented.iter().all(|h| h == CANARY_HEADER),
        "every git request carries the token as x-access-token: {} requests",
        presented.len()
    );
    // Nothing on disk holds the token or the header.
    let encoded = CANARY_HEADER.trim_start_matches("Basic ");
    for file in every_file(&cloned.path) {
        let bytes = std::fs::read(&file).expect("read");
        let text = String::from_utf8_lossy(&bytes);
        assert!(
            !text.contains(CANARY) && !text.contains(encoded),
            "{} holds the token",
            file.display()
        );
    }
    let git_config = std::fs::read_to_string(cloned.path.join(".git/config")).expect("config");
    assert!(!git_config.contains('@'), "{git_config}");
    assert!(!git_config.contains(CANARY), "{git_config}");
    assert!(
        !git_config.to_lowercase().contains("extraheader"),
        "{git_config}"
    );
    let _ = std::fs::remove_dir_all(&root);
}

// #3974: an investigation's file reads clone the source the way a run does
// (the same credential path, allowlist and limits), read the branch head,
// and leave nothing on disk once the reader is gone. No database.
#[cfg(feature = "loopback-git-http")]
#[tokio::test]
async fn an_investigation_checkout_reads_the_clone_and_is_removed() {
    use elitea_inventory_engine::files::{Checkout, Limits, Opener, SourceFiles};
    use std::sync::Arc;

    let root = scratch("files-checkout");
    repository(&root);
    let port = serve(&root).await;
    let jobs = root.join("jobs");
    std::fs::create_dir_all(&jobs).expect("jobs");
    let ingest_settings = settings(&jobs, "127.0.0.1");
    let key = GraphKey::new(
        ProjectId::from_test_number(7),
        ToolkitId::from_test_number(74),
    )
    .expect("key");
    let opener: Opener = Arc::new(move |source: Source| {
        let ingest_settings = ingest_settings.clone();
        Box::pin(async move {
            let (scratch, tree) =
                ingest::checkout(&ingest_settings, &source, key, &StopSignal::default()).await?;
            Checkout::open(tree, source.active_branch(), scratch).await
        })
    });
    let mut params = serde_json::Map::new();
    params.insert(
        "expanded_sources".to_owned(),
        json!([{"toolkit_id": 5, "type": "github", "name": "repo", "repository": "o/r",
                "github_configuration": {"base_url": format!("http://127.0.0.1:{port}")}}]),
    );
    let files = SourceFiles::from_params(
        &params,
        &["github".to_owned()],
        opener,
        elitea_content_source::Caller::default(),
        &elitea_inventory_engine::retrieval::view::GraphView::default(),
        Limits::default(),
    )
    .expect("a source");
    let text = files
        .read_file("repo", "src/app.py", None, None)
        .await
        .expect("the clone is read");
    assert!(text.contains("     1\tdef hello():"), "{text}");
    let missing = files
        .read_file("repo", "src/none.py", None, None)
        .await
        .expect_err("no such file");
    assert!(
        missing
            .message
            .contains("is not a file of source 'repo' (branch main)"),
        "{}",
        missing.message
    );
    let cloned = std::fs::read_dir(&jobs).expect("jobs").count();
    assert_eq!(cloned, 1, "one checkout for both reads");
    drop(files);
    assert_eq!(
        std::fs::read_dir(&jobs).expect("jobs").count(),
        0,
        "the checkout is removed with the reader"
    );
    let _ = std::fs::remove_dir_all(&root);
}
