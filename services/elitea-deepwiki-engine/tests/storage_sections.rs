//! The wiki section index (migration 0011, issue #3991) against PostgreSQL:
//! a publish writes the sections and their `wiki_section` vectors, a
//! republish replaces both, a deletion removes them, a project never sees
//! another's, and the hybrid search finds a section by an exact term and by
//! a paraphrase (its vector).

mod storage_common;

use elitea_deepwiki_engine::storage::StorageError;
use elitea_deepwiki_engine::storage::adapter::UnifiedDb;
use elitea_deepwiki_engine::storage::build::{Build, BuildSpace, PublishSettings, WikiRecord};
use elitea_deepwiki_engine::storage::rows::IndexNode;
use elitea_deepwiki_engine::storage::{WikiKey, delete};
use elitea_deepwiki_engine::wiki::sections::{WikiSection, split_page};
use sqlx::postgres::PgPool;
use storage_common as common;

const DIM: usize = 4;
const VERSION: &str = "20260102T030405-v1";

const OVERVIEW: &str = "# Overview\n\nThe notes service keeps notes.\n\n## Storage\n\nNotes are persisted in a PostgreSQL table called notes.\n\n## Search\n\nA trigram index answers lookups by title.\n";
const SETUP: &str = "# Setup\n\nRun make to build.\n\n```bash\n# not a heading\nmake\n```\n";

/// A unit vector along `axis`.
fn axis(axis: usize) -> Vec<f32> {
    let mut v = vec![0.0; DIM];
    v[axis] = 1.0;
    v
}

fn pages(prefix: &str) -> Vec<WikiSection> {
    let mut sections = split_page(&format!("{prefix}/wiki_pages/overview.md"), OVERVIEW);
    sections.extend(split_page(&format!("{prefix}/wiki_pages/setup.md"), SETUP));
    sections
}

/// The section vectors: storage on axis 1, search on axis 2, the rest on
/// axis 3; the node vector is axis 0.
fn section_vectors(sections: &[WikiSection]) -> Vec<(String, Vec<f32>)> {
    sections
        .iter()
        .map(|s| {
            let along = match s.slug.as_str() {
                "storage" => 1,
                "search" => 2,
                _ => 3,
            };
            (s.id(), axis(along))
        })
        .collect()
}

async fn staged(space: &BuildSpace, key: &WikiKey, sections: &[WikiSection]) -> Build {
    let mut build = space.begin(key).await.expect("begin");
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
    build
        .stage_sections(VERSION, sections)
        .await
        .expect("sections");
    build
        .stage_section_vectors(common::TEST_MODEL, &section_vectors(sections))
        .await
        .expect("section vectors");
    build
}

async fn publish(space: &BuildSpace, key: &WikiKey, sections: &[WikiSection]) {
    let counts = staged(space, key, sections)
        .await
        .publish(&WikiRecord::default())
        .await
        .expect("publish");
    assert_eq!(counts.sections, sections.len() as u64);
}

async fn section_ids(pool: &PgPool, key: &WikiKey) -> Vec<String> {
    sqlx::query_scalar(
        "SELECT section_id FROM wiki_sections WHERE project_id = $1 AND wiki_id = $2 \
         ORDER BY section_id",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_all(pool)
    .await
    .expect("sections")
}

#[tokio::test]
async fn a_publish_writes_the_sections_and_a_republish_replaces_them() {
    let Some(pool) = common::fresh_database("sections_publish").await else {
        return;
    };
    let (space, store) = common::dense_space(&pool, "sections");
    let key = common::key("acme--notes--main");
    let first = pages("w/versions/v1");
    publish(&space, &key, &first).await;
    let mut expected: Vec<String> = first.iter().map(WikiSection::id).collect();
    expected.sort();
    assert_eq!(section_ids(&pool, &key).await, expected);
    assert!(expected.contains(&"w/versions/v1/wiki_pages/overview.md#storage".to_owned()));
    // The fenced `# not a heading` did not open a section.
    assert_eq!(
        expected.iter().filter(|id| id.contains("setup.md")).count(),
        1
    );
    assert_eq!(store.sections(&key), expected);
    let version: String =
        sqlx::query_scalar("SELECT DISTINCT wiki_version_id FROM wiki_sections WHERE wiki_id = $1")
            .bind(key.wiki_id())
            .fetch_one(&pool)
            .await
            .expect("version");
    assert_eq!(version, VERSION);

    // The next version's pages replace them, rows and vectors (the old
    // generation is swept after the commit).
    let second = pages("w/versions/v2");
    publish(&space, &key, &second).await;
    let mut expected: Vec<String> = second.iter().map(WikiSection::id).collect();
    expected.sort();
    assert_eq!(section_ids(&pool, &key).await, expected);
    assert_eq!(store.sections(&key), expected);
}

#[tokio::test]
async fn a_deletion_removes_the_sections_of_its_project_only() {
    let Some(pool) = common::fresh_database("sections_delete").await else {
        return;
    };
    let (space, _store) = common::dense_space(&pool, "sections");
    let mine = common::key_in(1, "acme--notes--main");
    let theirs = common::key_in(2, "acme--notes--main");
    publish(&space, &mine, &pages("w/versions/v1")).await;
    publish(&space, &theirs, &pages("w/versions/v1")).await;
    let deleted = delete::delete_wiki(&pool, &mine, &PublishSettings::default())
        .await
        .expect("delete");
    assert_eq!(deleted.rows.sections, pages("w/versions/v1").len() as u64);
    assert_eq!(section_ids(&pool, &mine).await, [] as [String; 0]);
    assert_eq!(
        section_ids(&pool, &theirs).await.len(),
        pages("w/versions/v1").len()
    );
    // An abandoned build's staged sections go with it.
    let build = staged(&space, &mine, &pages("x")).await;
    build.abandon().await.expect("abandon");
    let staged: i64 = sqlx::query_scalar("SELECT count(*) FROM deepwiki_build.wiki_sections")
        .fetch_one(&pool)
        .await
        .expect("staged");
    assert_eq!(staged, 0);
}

#[tokio::test]
async fn the_search_finds_exact_terms_and_paraphrases_in_its_project() {
    let Some(pool) = common::fresh_database("sections_search").await else {
        return;
    };
    let (space, store) = common::dense_space(&pool, "sections");
    let key = common::key_in(1, "acme--notes--main");
    publish(&space, &key, &pages("w/versions/v1")).await;
    publish(
        &space,
        &common::key_in(2, "acme--notes--main"),
        &pages("other"),
    )
    .await;
    let db = UnifiedDb::new(pool.clone(), key.clone())
        .with_dense(common::dense(&store))
        .expecting_embedding_model(common::TEST_MODEL);

    // An exact term, lexically (no vector).
    let hits = db
        .search_sections("trigram", None, 5)
        .await
        .expect("search");
    assert_eq!(
        hits.first().map(|h| h.section.section_id.as_str()),
        Some("w/versions/v1/wiki_pages/overview.md#search")
    );
    assert!(hits.iter().all(|h| h.section.page_key.starts_with("w/")));

    // A paraphrase shares no term with the section; its vector finds it.
    let paraphrase = [0.0, 0.9, 0.1, 0.0];
    let hits = db
        .search_sections("where do records live", Some(&paraphrase[..]), 3)
        .await
        .expect("search");
    assert_eq!(
        hits.first().map(|h| h.section.section_id.as_str()),
        Some("w/versions/v1/wiki_pages/overview.md#storage")
    );

    // elitea-vector down: the search is lexical, not a failure.
    store.set_unavailable(true);
    let hits = db
        .search_sections("PostgreSQL table", Some(&paraphrase[..]), 3)
        .await
        .expect("lexical");
    assert_eq!(
        hits.first().map(|h| h.section.slug.as_str()),
        Some("storage")
    );
    store.set_unavailable(false);

    // Another model's question is refused, as the node search refuses it.
    let other = UnifiedDb::new(pool.clone(), key.clone())
        .with_dense(common::dense(&store))
        .expecting_embedding_model("another-model");
    assert!(matches!(
        other
            .search_sections("notes", Some(&paraphrase[..]), 3)
            .await,
        Err(StorageError::EmbeddingModelChanged { .. })
    ));

    // A page, in page order; an unknown page is empty.
    let page = db
        .page_sections("w/versions/v1/wiki_pages/overview.md")
        .await
        .expect("page");
    let slugs: Vec<&str> = page.iter().map(|s| s.slug.as_str()).collect();
    assert_eq!(slugs, ["overview", "storage", "search"]);
    assert_eq!(
        db.page_sections("nope.md").await.expect("page"),
        [] as [elitea_deepwiki_engine::storage::sections::SectionRecord; 0]
    );
    let listed = db.wiki_pages(10).await.expect("pages");
    assert_eq!(
        listed,
        [
            (
                "w/versions/v1/wiki_pages/overview.md".to_owned(),
                "Overview".to_owned()
            ),
            (
                "w/versions/v1/wiki_pages/setup.md".to_owned(),
                "Setup".to_owned()
            ),
        ]
    );
}

#[tokio::test]
async fn section_vectors_must_name_staged_sections_of_the_builds_model() {
    let Some(pool) = common::fresh_database("sections_refusals").await else {
        return;
    };
    let (space, _store) = common::dense_space(&pool, "sections");
    let key = common::key("acme--notes--main");
    let mut build = staged(&space, &key, &pages("w/versions/v1")).await;
    let refused = build
        .stage_section_vectors(common::TEST_MODEL, &[("w/nope.md#x".to_owned(), axis(0))])
        .await;
    assert!(
        matches!(refused, Err(StorageError::Publish(m)) if m.contains("staged no such section"))
    );
    let refused = build
        .stage_section_vectors(
            "another-model",
            &[(
                "w/versions/v1/wiki_pages/setup.md#setup".to_owned(),
                axis(0),
            )],
        )
        .await;
    assert!(matches!(refused, Err(StorageError::Publish(_))));
    let refused = build
        .stage_section_vectors(
            common::TEST_MODEL,
            &[(
                "w/versions/v1/wiki_pages/setup.md#setup".to_owned(),
                vec![1.0; DIM + 1],
            )],
        )
        .await;
    assert!(matches!(refused, Err(StorageError::Publish(m)) if m.contains("dimensions")));
    build.abandon().await.expect("abandon");
}
