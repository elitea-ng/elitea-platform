//! One regenerated page re-indexed (#3994 L7) against PostgreSQL: its
//! sections replace the page's live sections, and only that page's, while
//! the index holds its version; another version is refused and changes
//! nothing; the cluster columns and the wiki's row read back.

mod storage_common;

use elitea_deepwiki_engine::storage::StorageError;
use elitea_deepwiki_engine::storage::build::{PublishSettings, WikiRecord};
use elitea_deepwiki_engine::storage::page::{live_clusters, live_wiki, replace_page_sections};
use elitea_deepwiki_engine::storage::rows::IndexNode;
use elitea_deepwiki_engine::wiki::sections::{WikiSection, split_page};
use storage_common as common;

const VERSION: &str = "20261217T000000Z-0000000a";
const STORE: &str = "w/versions/v/wiki_pages/store.md";
const SETUP: &str = "w/versions/v/wiki_pages/setup.md";

fn sections() -> Vec<WikiSection> {
    let mut all = split_page(
        STORE,
        "# Store\n\nOld text.\n\n## Old heading\n\nGone soon.\n",
    );
    all.extend(split_page(SETUP, "# Setup\n\nRun make.\n"));
    all
}

#[tokio::test]
async fn a_regenerated_page_replaces_its_own_sections_in_its_version() {
    let Some(pool) = common::fresh_database("page_regenerate").await else {
        return;
    };
    let (space, _store) = common::dense_space(&pool, "page");
    let key = common::key("acme--notes--main");
    let mut build = space.begin(&key).await.expect("begin");
    build
        .stage_nodes(vec![IndexNode {
            node_id: "n0".into(),
            symbol_name: "store_note".into(),
            macro_cluster: Some(2),
            micro_cluster: Some(5),
            ..IndexNode::default()
        }])
        .await
        .expect("nodes");
    build
        .stage_sections(VERSION, &sections())
        .await
        .expect("sections");
    build
        .publish(&WikiRecord {
            wiki_version_id: Some(VERSION.into()),
            commit_hash: Some("c0ffee".into()),
            ..WikiRecord::default()
        })
        .await
        .expect("publish");

    let live = live_wiki(&pool, &key)
        .await
        .expect("wiki")
        .expect("indexed");
    assert_eq!(live.wiki_version_id.as_deref(), Some(VERSION));
    assert_eq!(live.commit_hash.as_deref(), Some("c0ffee"));
    let clusters = live_clusters(&pool, &key).await.expect("clusters");
    assert_eq!(clusters.get("n0"), Some(&(Some(2), Some(5))));

    let fresh = split_page(STORE, "# Store\n\nNew text.\n\n## New heading\n\nHere.\n");
    let settings = PublishSettings::default();
    let replaced = replace_page_sections(&pool, &key, VERSION, STORE, &fresh, &settings)
        .await
        .expect("replace");
    assert_eq!(replaced.sections, fresh.len() as u64);
    let ids: Vec<String> = sqlx::query_scalar(
        "SELECT section_id FROM wiki_sections WHERE project_id = $1 AND wiki_id = $2 ORDER BY section_id",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_all(&pool)
    .await
    .expect("ids");
    assert!(ids.contains(&format!("{STORE}#new-heading")), "{ids:?}");
    assert!(!ids.contains(&format!("{STORE}#old-heading")), "{ids:?}");
    // The other page is untouched.
    assert!(ids.contains(&format!("{SETUP}#setup")), "{ids:?}");

    // Another version is refused, and nothing changes.
    let refused = replace_page_sections(&pool, &key, "older", STORE, &sections(), &settings).await;
    assert!(
        matches!(refused, Err(StorageError::Publish(ref m)) if m.contains("not older")),
        "{refused:?}"
    );
    let after: i64 = sqlx::query_scalar("SELECT count(*) FROM wiki_sections WHERE page_key = $1")
        .bind(STORE)
        .fetch_one(&pool)
        .await
        .expect("count");
    assert_eq!(usize::try_from(after).ok(), Some(fresh.len()));

    // A wiki the index does not hold is refused too.
    let other = common::key("acme--other--main");
    assert!(
        replace_page_sections(&pool, &other, VERSION, STORE, &fresh, &settings)
            .await
            .is_err()
    );
    assert!(live_wiki(&pool, &other).await.expect("wiki").is_none());
}
