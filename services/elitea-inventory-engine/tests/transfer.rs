//! `import-graph` / `export-graph` (issue #1129, ADR-0027 §3) through the
//! real binary and PostgreSQL (needs `INVENTORY_TEST_DSN`): a graph.json the
//! Python engine wrote is imported, exported, and comes back as the same
//! document.

mod common;

use elitea_inventory_engine::store::{self, GraphKey};
use elitea_object_ids::{ProjectId, ToolkitId};
use serde_json::Value;
use std::io::Write as _;
use std::process::{Command, Output, Stdio};

/// Written by the Python `KnowledgeGraph.dump_to_json` (generators in
/// `fixtures/PROVENANCE.md`): one from the graph-store replay, one with embeddings and
/// community data.
const PYTHON_DOCUMENTS: [(&str, &str); 2] = [
    (
        "graph_store",
        include_str!("fixtures/graph_store/graph.golden.json"),
    ),
    (
        "retrieval_more",
        include_str!("../../../libs/rust/inventory-core/tests/fixtures/retrieval_more/graph.json"),
    ),
];

/// The canonical GUID text of project test number `n`, as the command line
/// names it.
fn project_text(n: u128) -> String {
    ProjectId::from_test_number(n).to_string()
}

/// The canonical GUID text of toolkit test number `n`.
fn toolkit_text(n: u128) -> String {
    ToolkitId::from_test_number(n).to_string()
}

fn engine(database: &str, arguments: &[&str], stdin: Option<&str>) -> Output {
    let mut child = Command::new(env!("CARGO_BIN_EXE_elitea-inventory-engine"))
        .args(arguments)
        .env(store::DSN_ENV, common::database_url(database))
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("the engine binary");
    if let Some(text) = stdin {
        child
            .stdin
            .take()
            .expect("stdin")
            .write_all(text.as_bytes())
            .expect("write stdin");
    }
    drop(child.stdin.take());
    child.wait_with_output().expect("the engine exits")
}

fn stderr(output: &Output) -> String {
    String::from_utf8_lossy(&output.stderr).into_owned()
}

/// The document with the parts an export stamps afresh set aside: the save
/// time (Python stamped every save too), and the ORDER of the ids in each
/// `_indices` entry — Python wrote `list(set)`, in string-hash order, so
/// two Python saves of one graph differ there too; here they are node order.
fn comparable(text: &str) -> Value {
    let mut document: Value = serde_json::from_str(text).expect("json");
    document["_metadata"]["last_saved"] = Value::Null;
    if let Some(indices) = document["_indices"].as_object_mut() {
        for index in indices.values_mut().filter_map(Value::as_object_mut) {
            for ids in index.values_mut().filter_map(Value::as_array_mut) {
                ids.sort_by_key(ToString::to_string);
            }
        }
    }
    document
}

#[tokio::test]
async fn a_python_graph_json_imports_and_exports_unchanged() {
    let Some(pool) = common::database("transfer").await else {
        return;
    };
    for (index, (name, document)) in PYTHON_DOCUMENTS.iter().enumerate() {
        let number = u128::try_from(index + 1).expect("id");
        let (project, toolkit) = (project_text(3), toolkit_text(number));
        let file =
            std::env::temp_dir().join(format!("inv-transfer-{name}-{}.json", std::process::id()));
        std::fs::write(&file, document).expect("write");
        let imported = engine(
            "transfer",
            &[
                "import-graph",
                "--project-id",
                &project,
                "--application-id",
                &toolkit,
                "--file",
                file.to_str().expect("utf-8"),
            ],
            None,
        );
        assert!(imported.status.success(), "{name}: {}", stderr(&imported));
        let python: Value = serde_json::from_str(document).expect("json");
        let nodes = python["nodes"].as_array().expect("nodes").len();
        assert!(
            stderr(&imported).starts_with(&format!("imported {nodes} entities and ")),
            "{}",
            stderr(&imported)
        );

        let exported = engine(
            "transfer",
            &[
                "export-graph",
                "--project-id",
                &project,
                "--application-id",
                &toolkit,
            ],
            None,
        );
        assert!(exported.status.success(), "{name}: {}", stderr(&exported));
        let text = String::from_utf8(exported.stdout).expect("utf-8");
        // Every link's `source` is its source node id in both: networkx
        // wrote it there, overwriting the edge's own provenance, and the
        // export writes the endpoint there again.
        assert_eq!(comparable(&text), comparable(document), "{name}");
        assert!(
            text.contains("\n  \"directed\": true,"),
            "json.dump(indent=2) layout"
        );

        // To a file, and idempotent: a re-import replaces it, revision + 1.
        let key = GraphKey::new(
            ProjectId::from_test_number(3),
            ToolkitId::from_test_number(number),
        )
        .expect("key");
        let before = store::revision(&pool, key).await.expect("revision");
        let again = engine(
            "transfer",
            &[
                "import-graph",
                "--project-id",
                &project,
                "--application-id",
                &toolkit,
                "-",
            ],
            Some(&text),
        );
        assert!(again.status.success(), "{}", stderr(&again));
        assert_eq!(
            store::revision(&pool, key).await.expect("revision"),
            before.map(|r| r + 1)
        );
        let out = file.with_extension("out.json");
        let to_file = engine(
            "transfer",
            &[
                "export-graph",
                "--project-id",
                &project,
                "--application-id",
                &toolkit,
                "--file",
                out.to_str().expect("utf-8"),
            ],
            None,
        );
        assert!(to_file.status.success(), "{}", stderr(&to_file));
        assert_eq!(
            comparable(&std::fs::read_to_string(&out).expect("exported file")),
            comparable(document)
        );
        let _ = std::fs::remove_file(&file);
        let _ = std::fs::remove_file(&out);
    }
}

#[tokio::test]
async fn what_cannot_be_imported_is_refused_and_nothing_is_written() {
    let Some(pool) = common::database("transfer_refused").await else {
        return;
    };
    let key = GraphKey::new(
        ProjectId::from_test_number(4),
        ToolkitId::from_test_number(40),
    )
    .expect("key");
    let (project, toolkit) = (project_text(4), toolkit_text(40));
    let import = |stdin: &str, extra: &[&str]| {
        let mut arguments = vec![
            "import-graph",
            "--project-id",
            project.as_str(),
            "--application-id",
            toolkit.as_str(),
        ];
        arguments.extend_from_slice(extra);
        engine("transfer_refused", &arguments, Some(stdin))
    };
    for (document, needle) in [
        (
            r#"{"directed": false, "nodes": []}"#,
            "the graph is undirected",
        ),
        (
            r#"{"multigraph": true, "nodes": []}"#,
            "the graph is a multigraph",
        ),
        (
            r#"{"nodes": [{"id": "a", "name": "x\u0000"}]}"#,
            "NUL character at /nodes/0/name",
        ),
        ("{", "it is not JSON"),
    ] {
        let refused = import(document, &[]);
        assert_eq!(refused.status.code(), Some(1), "{document}");
        assert!(
            stderr(&refused).contains(needle),
            "{document}: {}",
            stderr(&refused)
        );
        assert_eq!(store::revision(&pool, key).await.expect("revision"), None);
    }
    let usage = engine(
        "transfer_refused",
        &["import-graph", "--project-id", &project],
        None,
    );
    assert_eq!(usage.status.code(), Some(2));
    assert!(stderr(&usage).contains("needs --application-id"));
    let absent = toolkit_text(41);
    let missing = engine(
        "transfer_refused",
        &[
            "export-graph",
            "--project-id",
            &project,
            "--application-id",
            &absent,
        ],
        None,
    );
    assert_eq!(missing.status.code(), Some(1));
    assert!(
        stderr(&missing).contains(&format!(
            "no graph is stored for project {project}, toolkit {absent}"
        )),
        "{}",
        stderr(&missing)
    );

    // Native ingestion state: refused unless replacing it is asked for.
    let document = PYTHON_DOCUMENTS[0].1;
    assert!(import(document, &[]).status.success());
    sqlx::query(
        "INSERT INTO inventory_graph.documents (project_id, application_id, source_name, document_key, version)
         VALUES ('00000000-0000-0000-0000-000000000004', '00000000-0000-0000-0000-000000000040', 'repo', 'a.py', 'abc')",
    )
    .execute(&pool)
    .await
    .expect("a document version");
    let refused = import(document, &[]);
    assert_eq!(refused.status.code(), Some(1));
    assert!(
        stderr(&refused)
            .contains("already has native ingestion state (0 source(s), 1 document version(s))")
            && stderr(&refused).contains("--replace-ingestion-state"),
        "{}",
        stderr(&refused)
    );
    let replaced = import(document, &["--replace-ingestion-state"]);
    assert!(replaced.status.success(), "{}", stderr(&replaced));
    let left: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM inventory_graph.documents WHERE project_id = '00000000-0000-0000-0000-000000000004' AND application_id = '00000000-0000-0000-0000-000000000040'",
    )
    .fetch_one(&pool)
    .await
    .expect("count");
    assert_eq!(left, 0);
}

/// `export-graph` only reads: it never migrates the database it reads, and
/// a missing or older schema is a clear refusal. `import-graph` migrates.
#[tokio::test]
async fn export_does_not_migrate_and_refuses_a_missing_or_old_schema() {
    let Some(pool) = common::database("transfer_schema").await else {
        return;
    };
    let (project, toolkit) = (project_text(3), toolkit_text(1));
    let export = || {
        engine(
            "transfer_schema",
            &[
                "export-graph",
                "--project-id",
                &project,
                "--application-id",
                &toolkit,
            ],
            None,
        )
    };
    let ledger = store::LEDGER.table;
    let present = |pool: sqlx::PgPool| async move {
        sqlx::query_scalar::<_, bool>("SELECT to_regclass($1) IS NOT NULL")
            .bind(ledger)
            .fetch_one(&pool)
            .await
            .expect("to_regclass")
    };

    // A schema one migration behind: refused, and the ledger is untouched.
    let latest: String = sqlx::query_scalar(sqlx::AssertSqlSafe(format!(
        "DELETE FROM {ledger} WHERE version = (SELECT max(version) FROM {ledger}) RETURNING version"
    )))
    .fetch_one(&pool)
    .await
    .expect("forget the latest migration");
    let behind = export();
    assert!(!behind.status.success());
    assert!(
        stderr(&behind).contains("schema is behind") && stderr(&behind).contains(&latest),
        "{}",
        stderr(&behind)
    );
    let count: i64 = sqlx::query_scalar(sqlx::AssertSqlSafe(format!(
        "SELECT count(*) FROM {ledger} WHERE version = $1"
    )))
    .bind(&latest)
    .fetch_one(&pool)
    .await
    .expect("count");
    assert_eq!(count, 0, "export-graph applied a migration");

    // No schema at all: refused, and nothing is created.
    sqlx::raw_sql("DROP SCHEMA inventory_graph CASCADE")
        .execute(&pool)
        .await
        .expect("drop schema");
    let missing = export();
    assert!(!missing.status.success());
    assert!(
        stderr(&missing).contains("not set up") && stderr(&missing).contains("does not migrate"),
        "{}",
        stderr(&missing)
    );
    assert!(
        !present(pool.clone()).await,
        "export-graph created the schema"
    );

    // import-graph still migrates, and the export then serves.
    let imported = engine(
        "transfer_schema",
        &[
            "import-graph",
            "--project-id",
            &project,
            "--application-id",
            &toolkit,
            "-",
        ],
        Some(PYTHON_DOCUMENTS[0].1),
    );
    assert!(imported.status.success(), "{}", stderr(&imported));
    assert!(present(pool.clone()).await, "import-graph migrates");
    assert_eq!(store::schema_gap(&pool).await.expect("gap"), None);
    let served = export();
    assert!(served.status.success(), "{}", stderr(&served));
}
