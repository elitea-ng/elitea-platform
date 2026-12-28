//! The section index sync (migration 0012, issue #4013) against
//! PostgreSQL: a page edited in the reader replaces its sections and drops
//! its old vectors, so the next search finds the new text and not the old;
//! a wiki generated before the section index is backfilled, and a second
//! backfill changes nothing; another version, a wiki the index does not
//! hold and a store that cannot drop vectors are left alone; a publish
//! forgets what the sync recorded.

mod storage_common;

use elitea_deepwiki_engine::ask::embed::Embedder;
use elitea_deepwiki_engine::runner::StopSignal;
use elitea_deepwiki_engine::runner::maintenance;
use elitea_deepwiki_engine::storage::adapter::UnifiedDb;
use elitea_deepwiki_engine::storage::build::{Build, BuildSpace, PublishSettings, WikiRecord};
use elitea_deepwiki_engine::storage::dense::{DenseAccess, DenseIndex};
use elitea_deepwiki_engine::storage::rows::IndexNode;
use elitea_deepwiki_engine::storage::section_sync::{
    PageState, SyncState, Vectors, probe, sync_listing, sync_pages,
};
use elitea_deepwiki_engine::storage::{PROJECT_ARG, WikiKey};
use elitea_deepwiki_engine::wiki::sections::{WikiSection, split_page};
use serde_json::{Map, Value, json};
use sqlx::postgres::PgPool;
use std::time::Duration;
use storage_common as common;

const WIKI: &str = "acme--notes--main";
const VERSION: &str = "20261215T000000Z-bbbbbbbb";

const OVERVIEW: &str = "# Overview\n\nThe notes service keeps notes.\n\n## Storage\n\nNotes are persisted in a PostgreSQL table called notes.\n";
const EDITED: &str = "# Overview\n\nThe notes service keeps notes.\n\n## Storage\n\nNotes are archived in an object store bucket named coldvault.\n";
const SETUP: &str = "# Setup\n\nRun make to build.\n";

fn page_key(name: &str) -> String {
    format!("{WIKI}/versions/{VERSION}/wiki_pages/{name}")
}

fn sections() -> Vec<WikiSection> {
    let mut sections = split_page(&page_key("overview.md"), OVERVIEW);
    sections.extend(split_page(&page_key("setup.md"), SETUP));
    sections
}

/// A build with one node, and the given sections with a vector each.
async fn publish(space: &BuildSpace, key: &WikiKey, sections: &[WikiSection]) {
    let mut build: Build = space.begin(key).await.expect("begin");
    build
        .stage_nodes(vec![IndexNode {
            node_id: "n0".into(),
            symbol_name: "store_note".into(),
            source_text: "def store_note(): pass".into(),
            ..IndexNode::default()
        }])
        .await
        .expect("nodes");
    build
        .stage_embeddings(common::TEST_MODEL, [("n0", &[1.0, 0.0, 0.0, 0.0][..])])
        .await
        .expect("node vector");
    if !sections.is_empty() {
        build
            .stage_sections(VERSION, sections)
            .await
            .expect("sections");
        let vectors: Vec<(String, Vec<f32>)> = sections
            .iter()
            .map(|s| (s.id(), vec![0.0, 1.0, 0.0, 0.0]))
            .collect();
        build
            .stage_section_vectors(common::TEST_MODEL, &vectors)
            .await
            .expect("section vectors");
    }
    build
        .publish(&WikiRecord::default())
        .await
        .expect("publish");
}

fn printed(page: &str, fingerprint: &str) -> PageState {
    PageState {
        page_key: page_key(page),
        fingerprint: fingerprint.to_owned(),
        markdown: None,
    }
}

fn with_text(page: &str, fingerprint: &str, markdown: &str) -> PageState {
    PageState {
        markdown: Some(markdown.to_owned()),
        ..printed(page, fingerprint)
    }
}

async fn found(pool: &PgPool, key: &WikiKey, query: &str) -> Vec<String> {
    UnifiedDb::new(pool.clone(), key.clone())
        .search_sections(query, None, 5)
        .await
        .expect("search")
        .into_iter()
        .map(|hit| hit.section.section_id)
        .collect()
}

async fn recorded(pool: &PgPool, key: &WikiKey) -> i64 {
    sqlx::query_scalar(
        "SELECT count(*) FROM wiki_section_pages WHERE project_id = $1 AND wiki_id = $2",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_one(pool)
    .await
    .expect("recorded")
}

#[tokio::test]
async fn an_edited_page_replaces_its_sections_and_drops_their_vectors() {
    let Some(pool) = common::fresh_database("section_sync_edit").await else {
        return;
    };
    let (space, store) = common::dense_space(&pool, "section-sync");
    let key = common::key(WIKI);
    publish(&space, &key, &sections()).await;
    let dense = common::dense(&store).expect("dense");
    let vectors = Vectors::Store(&dense);
    let storage_id = format!("{}#storage", page_key("overview.md"));
    assert!(store.sections(&key).contains(&storage_id));

    // After a generation nothing is recorded: both pages are stale, and
    // their text is what the generation indexed, so nothing is rewritten.
    let pages = [printed("overview.md", "t1|10"), printed("setup.md", "t1|5")];
    let compared = sync_pages(&pool, &key, VERSION, &pages, vectors, None)
        .await
        .expect("compare");
    assert_eq!(compared.state, SyncState::Synced);
    assert_eq!(
        compared.stale,
        [page_key("overview.md"), page_key("setup.md")]
    );
    let read = [
        with_text("overview.md", "t1|10", OVERVIEW),
        with_text("setup.md", "t1|5", SETUP),
    ];
    let synced = sync_pages(&pool, &key, VERSION, &read, vectors, None)
        .await
        .expect("sync");
    assert_eq!(synced.unchanged, 2);
    assert_eq!(synced.reindexed, [] as [String; 0]);
    assert_eq!(synced.vectors_dropped, 0);
    assert!(store.sections(&key).contains(&storage_id));
    let again = sync_pages(&pool, &key, VERSION, &pages, vectors, None)
        .await
        .expect("compare");
    assert!(again.stale.is_empty(), "{again:?}");

    // The reader edits the overview: the next question's sync re-indexes it.
    assert_eq!(found(&pool, &key, "coldvault").await, [] as [String; 0]);
    let edited = sync_pages(
        &pool,
        &key,
        VERSION,
        &[with_text("overview.md", "t2|11", EDITED)],
        vectors,
        None,
    )
    .await
    .expect("sync the edit");
    assert_eq!(edited.reindexed, [page_key("overview.md")]);
    assert_eq!(edited.sections_written, 2);
    assert_eq!(edited.sections_removed, 2);
    assert_eq!(edited.vectors_dropped, 2);
    assert_eq!(
        found(&pool, &key, "coldvault").await.first(),
        Some(&storage_id)
    );
    assert!(
        !found(&pool, &key, "PostgreSQL table")
            .await
            .contains(&storage_id),
        "the old text is still found"
    );
    // The overview's old vectors are gone; the setup page keeps its own.
    let left = store.sections(&key);
    assert!(
        !left.iter().any(|id| id.contains("overview.md")),
        "{left:?}"
    );
    assert!(left.iter().any(|id| id.contains("setup.md")), "{left:?}");
}

#[tokio::test]
async fn a_wiki_without_sections_is_backfilled_once() {
    let Some(pool) = common::fresh_database("section_sync_backfill").await else {
        return;
    };
    let (space, _store) = common::dense_space(&pool, "section-sync");
    let key = common::key(WIKI);
    // A wiki generated before the section index: nodes, no sections.
    publish(&space, &key, &[]).await;
    let before = probe(&pool, &key).await.expect("probe");
    assert!(before.indexed);
    assert_eq!(before.version, None);
    assert_eq!(found(&pool, &key, "persisted").await, [] as [String; 0]);

    let read = [
        with_text("overview.md", "t1|10", OVERVIEW),
        with_text("setup.md", "t1|5", SETUP),
    ];
    // No vectors to drop: the sync needs no bearer for new pages.
    let first = sync_pages(&pool, &key, VERSION, &read, Vectors::Off, None)
        .await
        .expect("backfill");
    assert_eq!(first.reindexed.len(), 2);
    assert_eq!(first.sections_written, sections().len() as u64);
    assert_eq!(
        probe(&pool, &key).await.expect("probe").version.as_deref(),
        Some(VERSION)
    );
    assert_eq!(
        found(&pool, &key, "persisted").await.first(),
        Some(&format!("{}#storage", page_key("overview.md")))
    );

    // Twice: nothing is stale, and the same text rewrites nothing.
    let pages = [printed("overview.md", "t1|10"), printed("setup.md", "t1|5")];
    let compared = sync_pages(&pool, &key, VERSION, &pages, Vectors::Off, None)
        .await
        .expect("compare");
    assert!(compared.stale.is_empty(), "{compared:?}");
    let second = sync_pages(&pool, &key, VERSION, &read, Vectors::Off, None)
        .await
        .expect("again");
    assert_eq!(second.unchanged, 2);
    assert_eq!(second.sections_written, 0);
}

#[tokio::test]
async fn other_versions_missing_wikis_and_unusable_stores_are_left_alone() {
    let Some(pool) = common::fresh_database("section_sync_refusals").await else {
        return;
    };
    let (space, store) = common::dense_space(&pool, "section-sync");
    let key = common::key(WIKI);

    // The index does not hold the wiki.
    let none = sync_pages(
        &pool,
        &key,
        VERSION,
        &[with_text("overview.md", "t", OVERVIEW)],
        Vectors::Off,
        None,
    )
    .await
    .expect("sync");
    assert_eq!(none.state, SyncState::NoIndex);
    assert!(!probe(&pool, &key).await.expect("probe").indexed);

    publish(&space, &key, &sections()).await;
    // Another version than the index's.
    let other = sync_pages(
        &pool,
        &key,
        "20261216T000000Z-cccccccc",
        &[with_text("overview.md", "t", EDITED)],
        Vectors::Off,
        None,
    )
    .await
    .expect("sync");
    assert_eq!(other.state, SyncState::OtherVersion);
    assert_eq!(other.indexed_version, VERSION);

    // A store that cannot be used: the edit is refused, nothing committed.
    let refused = sync_pages(
        &pool,
        &key,
        VERSION,
        &[with_text("overview.md", "t2", EDITED)],
        Vectors::Missing("no bearer"),
        None,
    )
    .await;
    assert!(refused.is_err());
    assert_eq!(found(&pool, &key, "coldvault").await, [] as [String; 0]);
    assert_eq!(recorded(&pool, &key).await, 0);
    assert!(
        store
            .sections(&key)
            .iter()
            .any(|id| id.contains("overview.md"))
    );

    // A republish forgets what the sync recorded.
    let dense = common::dense(&store).expect("dense");
    sync_pages(
        &pool,
        &key,
        VERSION,
        &[with_text("setup.md", "t1", SETUP)],
        Vectors::Store(&dense),
        None,
    )
    .await
    .expect("sync");
    assert_eq!(recorded(&pool, &key).await, 1);
    publish(&space, &key, &sections()).await;
    assert_eq!(recorded(&pool, &key).await, 0);
}

fn arguments(project: u128, extra: &Value) -> Map<String, Value> {
    let mut map = extra.as_object().cloned().unwrap_or_default();
    map.insert(PROJECT_ARG.to_owned(), json!(storage_common::guid(project)));
    map
}

#[tokio::test(flavor = "multi_thread")]
async fn the_tool_names_the_wiki_as_ask_does_and_syncs_its_pages() {
    let Some(pool) = common::fresh_database("section_sync_tool").await else {
        return;
    };
    let (space, _store) = common::dense_space(&pool, "section-sync");
    let settings = PublishSettings::default();
    let run = |args: Map<String, Value>| {
        let pool = pool.clone();
        async move {
            maintenance::run(
                maintenance::SYNC_WIKI_SECTIONS,
                &args,
                &pool,
                &settings,
                Duration::from_hours(1),
                DenseAccess::Off,
                &StopSignal::default(),
            )
            .await
        }
    };
    let wiki = json!({"repo_config": {"repository": "acme/notes", "branch": "main"}});
    let probed = run(arguments(common::PROJECT, &wiki)).await.expect("probe");
    let wiki_id = probed["wiki_id"].as_str().expect("wiki id").to_owned();
    assert_eq!(probed["state"], "no_index");

    publish(&space, &common::key(&wiki_id), &[]).await;
    let probed = run(arguments(common::PROJECT, &wiki)).await.expect("probe");
    assert_eq!(probed["state"], "indexed");
    assert_eq!(probed["indexed_version"], Value::Null);

    let key = format!("{wiki_id}/versions/{VERSION}/wiki_pages/overview.md");
    let mut request = wiki.clone();
    request["wiki_version_id"] = json!(VERSION);
    request["pages"] = json!([{"page_key": key, "fingerprint": "t1|10", "markdown": OVERVIEW}]);
    let synced = run(arguments(common::PROJECT, &request))
        .await
        .expect("sync");
    assert_eq!(synced["state"], "synced");
    assert_eq!(synced["reindexed"], json!([key]));

    // A page of another wiki, or a project not stamped, is refused.
    request["pages"] =
        json!([{"page_key": "other--wiki--main/wiki_pages/a.md", "fingerprint": "t"}]);
    assert!(run(arguments(common::PROJECT, &request)).await.is_err());
    assert!(
        run(wiki.as_object().cloned().unwrap_or_default())
            .await
            .is_err()
    );
    // Another project's stamp finds no index of this wiki.
    let elsewhere = run(arguments(common::PROJECT + 1, &wiki))
        .await
        .expect("probe");
    assert_eq!(elsewhere["state"], "no_index");
}

/// The stand-in embedding model: every text on axis 2.
fn along_two(_: &str) -> Vec<f64> {
    vec![0.0, 0.0, 1.0, 0.0]
}

#[tokio::test(flavor = "multi_thread")]
async fn an_edit_is_embedded_with_the_wikis_model_or_kept_keyword_only() {
    let Some(pool) = common::fresh_database("section_sync_embed").await else {
        return;
    };
    let (space, store) = common::dense_space(&pool, "section-sync");
    let wiki = json!({"repo_config": {"repository": "acme/notes", "branch": "main"}});
    let probed = maintenance::run(
        maintenance::SYNC_WIKI_SECTIONS,
        &arguments(common::PROJECT, &wiki),
        &pool,
        &PublishSettings::default(),
        Duration::from_hours(1),
        DenseAccess::Off,
        &StopSignal::default(),
    )
    .await
    .expect("probe");
    let wiki_id = probed["wiki_id"].as_str().expect("wiki id").to_owned();
    let key = common::key(&wiki_id);
    let page = format!("{wiki_id}/versions/{VERSION}/wiki_pages/overview.md");
    publish(&space, &key, &split_page(&page, OVERVIEW)).await;
    let sync =
        |markdown: &'static str, fingerprint: &'static str, embedder: fn(&str) -> Embedder| {
            let mut request = wiki.clone();
            request["wiki_version_id"] = json!(VERSION);
            request["pages"] =
                json!([{"page_key": page, "fingerprint": fingerprint, "markdown": markdown}]);
            let pool = pool.clone();
            let store = store.clone();
            async move {
                maintenance::run_sync(
                    &arguments(common::PROJECT, &request),
                    &pool,
                    DenseAccess::Ready(DenseIndex::memory(store)),
                    &embedder,
                    &StopSignal::default(),
                )
                .await
            }
        };
    // Embedded: the edited sections get vectors in the wiki's generation.
    let embedded = sync(EDITED, "t2", |_| Embedder::Fixed(along_two))
        .await
        .expect("sync");
    assert_eq!(embedded["reindexed"], json!([page]));
    assert_eq!(embedded["vectors_written"], 2);
    let storage_id = format!("{page}#storage");
    assert!(store.sections(&key).contains(&storage_id));
    // The model plane refuses: the edit still lands, keyword only.
    let refused = sync(OVERVIEW, "t3", |_| Embedder::None)
        .await
        .expect("sync");
    assert_eq!(refused["reindexed"], json!([page]));
    assert_eq!(refused["vectors_written"], 0);
    assert!(!store.sections(&key).contains(&storage_id));
    assert_eq!(
        found(&pool, &key, "PostgreSQL table").await.first(),
        Some(&storage_id)
    );
}

#[tokio::test]
async fn a_page_gone_from_the_listing_loses_its_sections_and_vectors() {
    let Some(pool) = common::fresh_database("section_sync_prune").await else {
        return;
    };
    let (space, store) = common::dense_space(&pool, "section-sync");
    let key = common::key(WIKI);
    publish(&space, &key, &sections()).await;
    let dense = common::dense(&store).expect("dense");
    // A partial page list removes nothing.
    let partial = sync_pages(
        &pool,
        &key,
        VERSION,
        &[printed("overview.md", "t1|10")],
        Vectors::Store(&dense),
        None,
    )
    .await
    .expect("compare");
    assert_eq!(partial.pages_removed, [] as [String; 0]);
    assert!(
        store
            .sections(&key)
            .iter()
            .any(|id| id.contains("setup.md"))
    );
    // The whole listing without the setup page: it was deleted.
    let listed = sync_listing(
        &pool,
        &key,
        VERSION,
        &[printed("overview.md", "t1|10")],
        Vectors::Store(&dense),
    )
    .await
    .expect("listing");
    assert_eq!(listed.pages_removed, [page_key("setup.md")]);
    assert_eq!(listed.vectors_dropped, 1);
    assert!(
        !store
            .sections(&key)
            .iter()
            .any(|id| id.contains("setup.md"))
    );
    assert_eq!(found(&pool, &key, "make").await, [] as [String; 0]);
    assert!(
        store
            .sections(&key)
            .iter()
            .any(|id| id.contains("overview.md"))
    );
}
