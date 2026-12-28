//! The tests against a real Qdrant.
//!
//! They run when `GRAPH_SEARCH_TEST_QDRANT_URL` names a Qdrant by its gRPC
//! URL (for example `http://127.0.0.1:6334`). Without it each test prints
//! `SKIPPED` and returns, unless `GRAPH_SEARCH_TEST_REQUIRE_QDRANT=1` (CI),
//! which turns the skip into a failure. Every test makes its own collection
//! with the `graphtest_` prefix and drops it at the end.
//!
//! The graph is small and its answers are known:
//!
//! ```text
//! A -r1- B -r2- C -r3- D        r4: A-H (chunk c3, restricted d_sec)
//! B -r8- W                      r5: H-Z (chunk c3, restricted d_sec)
//! A -r6- M (M also in c3)       r6: M comes from public c1 and restricted c3
//! A -r7- P (chunk c5, d_sec2)   r7: public ends, but only a restricted chunk
//! ```

use std::collections::BTreeSet;
use std::time::Duration;

use elitea_graph_search_test::filter::{Reader, build};
use elitea_graph_search_test::ids::{point_id, relation_key};
use elitea_graph_search_test::layout::{Address, TestCollection};
use elitea_graph_search_test::model::{ChunkIn, EntityIn, Graph, Kind, RelationIn, Scope};
use elitea_graph_search_test::points::graph_points;
use elitea_graph_search_test::search::{Config, Outcome, Question, Searcher, Variant};
use elitea_graph_search_test::store::Store;
use qdrant_client::Payload;
use qdrant_client::qdrant::{NamedVectors, PointStruct, Vector};

const DIMENSION: u32 = 10;

fn qdrant_url() -> Option<String> {
    let url = std::env::var("GRAPH_SEARCH_TEST_QDRANT_URL")
        .ok()
        .filter(|url| !url.is_empty());
    assert!(
        url.is_some() || std::env::var("GRAPH_SEARCH_TEST_REQUIRE_QDRANT").as_deref() != Ok("1"),
        "GRAPH_SEARCH_TEST_REQUIRE_QDRANT=1 but GRAPH_SEARCH_TEST_QDRANT_URL is not set"
    );
    url
}

macro_rules! require_qdrant {
    () => {
        match qdrant_url() {
            Some(url) => url,
            None => {
                eprintln!("SKIPPED: GRAPH_SEARCH_TEST_QDRANT_URL is not set");
                return;
            }
        }
    };
}

fn axis(i: usize) -> Vec<f32> {
    let mut v = vec![0.0; DIMENSION as usize];
    v[i] = 1.0;
    v
}

fn scope() -> Scope {
    Scope {
        project: "p1".to_owned(),
        namespace: "n1".to_owned(),
        generation: "g1".to_owned(),
    }
}

fn chunk(id: &str, document: &str, restricted: bool, text: &str, vector: Vec<f32>) -> ChunkIn {
    ChunkIn {
        id: id.to_owned(),
        document: document.to_owned(),
        text: text.to_owned(),
        vector,
        restricted,
    }
}

fn entity(id: &str, name: &str, description: &str, axis_no: usize, chunks: &[&str]) -> EntityIn {
    EntityIn {
        id: id.to_owned(),
        name: name.to_owned(),
        kind: "thing".to_owned(),
        description: description.to_owned(),
        vector: axis(axis_no),
        chunk_ids: chunks.iter().copied().map(String::from).collect(),
        restricted_sources: Vec::new(),
    }
}

fn relation(source: &str, target: &str, names: (&str, &str), chunk: &str) -> RelationIn {
    RelationIn {
        source: source.to_owned(),
        target: target.to_owned(),
        source_name: names.0.to_owned(),
        target_name: names.1.to_owned(),
        kind: "links".to_owned(),
        sentence: format!("{} links {}", names.0, names.1),
        vector: axis(9),
        chunk_ids: vec![chunk.to_owned()],
        restricted_sources: Vec::new(),
    }
}

/// The graph of the module comment.
fn fixture() -> Graph {
    let mut c3 = axis(4);
    c3[9] = 0.5;
    let mut graph = Graph {
        chunks: vec![
            chunk(
                "c1",
                "d1",
                false,
                "Alpha publishes events to Beta.",
                axis(9),
            ),
            chunk(
                "c2",
                "d2",
                false,
                "Beta persists records to Gamma.",
                axis(9),
            ),
            chunk(
                "c3",
                "d_sec",
                true,
                "Hnamehidden relays secretword to Zeta.",
                c3,
            ),
            chunk("c4", "d1", false, "Gamma replicates to Delta.", axis(9)),
            chunk(
                "c5",
                "d_sec2",
                true,
                "Pi pairs with Alpha, secretpair.",
                axis(7),
            ),
        ],
        entities: vec![
            entity("A", "Alpha", "Alpha service known as Zorblax", 0, &["c1"]),
            entity("B", "Beta", "Beta queue", 1, &["c1"]),
            entity("C", "Gamma", "Gamma database", 2, &["c2"]),
            entity("D", "Delta", "Delta cache", 3, &["c4"]),
            entity("H", "Hidden", "Hnamehidden secret node", 4, &["c3"]),
            entity("M", "Mixed", "Mixed intake", 5, &["c1", "c3"]),
            entity("Z", "Zeta", "Zeta behind the hidden node", 6, &["c3"]),
            entity("P", "Pi", "Pi partner", 7, &["c1"]),
            entity("W", "Omega", "Omega mirror", 8, &["c2"]),
        ],
        relations: vec![
            relation("A", "B", ("Alpha", "Beta"), "c1"),
            relation("B", "C", ("Beta", "Gamma"), "c2"),
            relation("C", "D", ("Gamma", "Delta"), "c4"),
            relation("A", "H", ("Alpha", "Hidden"), "c3"),
            relation("H", "Z", ("Hidden", "Zeta"), "c3"),
            relation("A", "M", ("Alpha", "Mixed"), "c1"),
            relation("A", "P", ("Alpha", "Pi"), "c5"),
            relation("B", "W", ("Beta", "Omega"), "c2"),
        ],
    };
    graph.derive_sources().expect("derive");
    graph
}

fn fact_id(source: &str, target: &str) -> String {
    point_id(
        &scope(),
        Kind::Relation,
        &relation_key(source, "links", target),
    )
    .to_string()
}

fn chunk_id(id: &str) -> String {
    point_id(&scope(), Kind::Chunk, id).to_string()
}

fn fact_ids(outcome: &Outcome) -> BTreeSet<String> {
    outcome.facts.iter().map(|fact| fact.id.clone()).collect()
}

fn chunk_ids(outcome: &Outcome) -> BTreeSet<String> {
    outcome
        .chunks
        .iter()
        .map(|chunk| chunk.id.clone())
        .collect()
}

fn expect_facts(pairs: &[(&str, &str)]) -> BTreeSet<String> {
    pairs.iter().map(|(s, t)| fact_id(s, t)).collect()
}

fn expect_chunks(ids: &[&str]) -> BTreeSet<String> {
    ids.iter().map(|id| chunk_id(id)).collect()
}

async fn setup(url: &str, test: &str, graph: &Graph) -> (Store, TestCollection) {
    let store = Store::connect(&Address::explicit(url).expect("address")).expect("client");
    let collection =
        TestCollection::new(&format!("graphtest_{test}_{}", std::process::id())).expect("name");
    store.drop_collection(&collection).await.expect("drop");
    store.create(&collection, DIMENSION).await.expect("create");
    store
        .load(&collection, &scope(), graph)
        .await
        .expect("load");
    (store, collection)
}

async fn finish(store: &Store, collection: &TestCollection) {
    store.drop_collection(collection).await.expect("drop");
}

fn reader(documents: &[&str]) -> Reader {
    Reader::new(documents.iter().copied().map(String::from))
}

async fn search(
    store: &Store,
    collection: &TestCollection,
    reader: &Reader,
    variant: Variant,
    question: &Question,
    parts: &[Question],
) -> Outcome {
    let config = Config {
        seed_limit: 1,
        ..Config::default()
    };
    let scope = scope();
    Searcher {
        store,
        collection,
        scope: &scope,
        reader,
        config: &config,
    }
    .run(variant, question, parts)
    .await
    .expect("search")
}

fn zorblax() -> Question {
    Question {
        text: "Zorblax".to_owned(),
        vector: axis(0),
    }
}

#[tokio::test]
async fn one_hop_and_two_hops_find_the_known_facts() {
    let url = require_qdrant!();
    let (store, collection) = setup(&url, "hops", &fixture()).await;
    let everyone = reader(&["d_sec", "d_sec2"]);
    let one = search(&store, &collection, &everyone, Variant::C, &zorblax(), &[]).await;
    assert_eq!(
        fact_ids(&one),
        expect_facts(&[("A", "B"), ("A", "H"), ("A", "M"), ("A", "P")])
    );
    assert_eq!(one.seed_names, vec!["Alpha"]);
    let two = search(&store, &collection, &everyone, Variant::D, &zorblax(), &[]).await;
    assert_eq!(
        fact_ids(&two),
        expect_facts(&[
            ("A", "B"),
            ("A", "H"),
            ("A", "M"),
            ("A", "P"),
            ("B", "C"),
            ("B", "W"),
            ("H", "Z"),
        ])
    );
    // Three hops away: not reached in two.
    assert!(!fact_ids(&two).contains(&fact_id("C", "D")));
    // The facts of hop 0 rank above the facts of hop 2 only by score, but
    // every fact the walk found has a chunk in the result.
    assert_eq!(chunk_ids(&two), expect_chunks(&["c1", "c2", "c3", "c5"]));
    finish(&store, &collection).await;
}

#[tokio::test]
async fn an_outsider_gets_only_the_public_facts_at_every_step() {
    let url = require_qdrant!();
    let (store, collection) = setup(&url, "outsider", &fixture()).await;
    let outsider = Reader::outsider();
    let one = search(&store, &collection, &outsider, Variant::C, &zorblax(), &[]).await;
    assert_eq!(fact_ids(&one), expect_facts(&[("A", "B")]));
    assert_eq!(chunk_ids(&one), expect_chunks(&["c1"]));
    let two = search(&store, &collection, &outsider, Variant::D, &zorblax(), &[]).await;
    // H is hidden, so Z is not reached through it; M mixes a public and a
    // restricted source, so the fact to it is hidden; r7 stays only in a
    // restricted chunk, so it is hidden between two public entities.
    assert_eq!(
        fact_ids(&two),
        expect_facts(&[("A", "B"), ("B", "C"), ("B", "W")])
    );
    assert_eq!(chunk_ids(&two), expect_chunks(&["c1", "c2"]));
    for needle in [
        "Hidden",
        "Zeta",
        "Mixed",
        "Hnamehidden",
        "secretword",
        "secretpair",
        "relays",
        "Pi",
    ] {
        assert!(!two.all_text().contains(needle), "{needle} leaked");
        assert!(!one.all_text().contains(needle), "{needle} leaked");
    }
    finish(&store, &collection).await;
}

#[tokio::test]
async fn a_reader_of_one_document_sees_what_derives_from_it_and_no_more() {
    let url = require_qdrant!();
    let (store, collection) = setup(&url, "partial", &fixture()).await;
    let reader = reader(&["d_sec"]);
    let one = search(&store, &collection, &reader, Variant::C, &zorblax(), &[]).await;
    assert_eq!(
        fact_ids(&one),
        expect_facts(&[("A", "B"), ("A", "H"), ("A", "M")])
    );
    let two = search(&store, &collection, &reader, Variant::D, &zorblax(), &[]).await;
    // H and M are readable, so the path A-H-Z is the middle of a path that
    // this reader may walk; the other restricted document stays hidden.
    assert_eq!(
        fact_ids(&two),
        expect_facts(&[
            ("A", "B"),
            ("A", "H"),
            ("A", "M"),
            ("B", "C"),
            ("B", "W"),
            ("H", "Z"),
        ])
    );
    for needle in ["secretpair", "Pi"] {
        assert!(!two.all_text().contains(needle), "{needle} leaked");
    }
    finish(&store, &collection).await;
}

#[tokio::test]
async fn a_hidden_entity_is_not_a_seed() {
    let url = require_qdrant!();
    let (store, collection) = setup(&url, "seed", &fixture()).await;
    let about_hidden = Question {
        text: "Hnamehidden".to_owned(),
        vector: axis(4),
    };
    let outsider = Reader::outsider();
    for variant in [Variant::C, Variant::D] {
        let outcome = search(&store, &collection, &outsider, variant, &about_hidden, &[]).await;
        assert!(!outcome.seed_names.contains(&"Hidden".to_owned()));
        for needle in ["Hidden", "Zeta", "Hnamehidden", "secretword", "relays"] {
            assert!(!outcome.all_text().contains(needle), "{needle} leaked");
        }
    }
    let reader = reader(&["d_sec"]);
    let outcome = search(&store, &collection, &reader, Variant::C, &about_hidden, &[]).await;
    assert_eq!(outcome.seed_names, vec!["Hidden"]);
    assert!(fact_ids(&outcome).contains(&fact_id("H", "Z")));
    finish(&store, &collection).await;
}

#[tokio::test]
async fn plain_search_and_split_search_apply_the_same_rule() {
    let url = require_qdrant!();
    let (store, collection) = setup(&url, "plain", &fixture()).await;
    let secret = Question {
        text: "secretword".to_owned(),
        vector: axis(4),
    };
    let parts = vec![
        Question {
            text: "Alpha publishes events".to_owned(),
            vector: axis(9),
        },
        secret.clone(),
    ];
    let outsider = Reader::outsider();
    for outcome in [
        search(&store, &collection, &outsider, Variant::A, &secret, &[]).await,
        search(&store, &collection, &outsider, Variant::B, &secret, &parts).await,
    ] {
        assert_eq!(chunk_ids(&outcome), expect_chunks(&["c1", "c2", "c4"]));
        assert!(!outcome.all_text().contains("secretword"));
    }
    let reader = reader(&["d_sec"]);
    for outcome in [
        search(&store, &collection, &reader, Variant::A, &secret, &[]).await,
        search(&store, &collection, &reader, Variant::B, &secret, &parts).await,
    ] {
        assert!(chunk_ids(&outcome).contains(&chunk_id("c3")));
        assert!(!chunk_ids(&outcome).contains(&chunk_id("c5")));
    }
    finish(&store, &collection).await;
}

#[tokio::test]
async fn the_visibility_filter_returns_exactly_the_subset_points() {
    let url = require_qdrant!();
    let sources: [&[&str]; 7] = [
        &[],
        &["a"],
        &["a", "b"],
        &["c"],
        &["a", "c"],
        &["a", "b", "c"],
        &["b"],
    ];
    let mut graph = Graph::default();
    for (i, set) in sources.iter().enumerate() {
        let mut one = relation(&format!("s{i}"), &format!("t{i}"), ("S", "T"), "c");
        one.restricted_sources = set.iter().copied().map(String::from).collect();
        graph.relations.push(one);
    }
    let (store, collection) = setup(&url, "subset", &graph).await;
    for mask in 0..8_u32 {
        let readable: Vec<&str> = ["a", "b", "c"]
            .iter()
            .enumerate()
            .filter(|(i, _)| ((mask >> i) & 1) == 1)
            .map(|(_, d)| *d)
            .collect();
        let expected: BTreeSet<String> = sources
            .iter()
            .enumerate()
            .filter(|(_, set)| set.iter().all(|d| readable.contains(d)))
            .map(|(i, _)| {
                point_id(
                    &scope(),
                    Kind::Relation,
                    &relation_key(&format!("s{i}"), "links", &format!("t{i}")),
                )
                .to_string()
            })
            .collect();
        let filter = build(&scope(), &reader(&readable), &[Kind::Relation], Vec::new());
        let found: BTreeSet<String> = store
            .scroll(&collection, &filter)
            .await
            .expect("scroll")
            .into_iter()
            .map(|hit| hit.id)
            .collect();
        assert_eq!(found, expected, "reader of {readable:?}");
    }
    finish(&store, &collection).await;
}

#[tokio::test]
async fn a_point_without_the_visibility_fields_is_never_returned() {
    let url = require_qdrant!();
    let (store, collection) = setup(&url, "novis", &Graph::default()).await;
    let payload = Payload::try_from(serde_json::json!({
        "project": "p1",
        "namespace": "n1",
        "generation": "g1",
        "kind": "relation",
    }))
    .expect("payload");
    let vectors = NamedVectors::default().add_vector("dense", Vector::new_dense(axis(9)));
    let stray = PointStruct::new(
        "00000000-0000-4000-8000-000000000001".to_owned(),
        vectors,
        payload,
    );
    store
        .upsert(&collection, vec![stray])
        .await
        .expect("upsert");
    for who in [Reader::outsider(), reader(&["a"])] {
        let filter = build(&scope(), &who, &[Kind::Relation], Vec::new());
        let found = store.scroll(&collection, &filter).await.expect("scroll");
        assert_eq!(found.len(), 0, "a stray point was returned to {who:?}");
    }
    finish(&store, &collection).await;
}

#[tokio::test]
async fn loading_twice_changes_nothing_and_a_new_generation_is_separate() {
    let url = require_qdrant!();
    let graph = fixture();
    let (store, collection) = setup(&url, "twice", &graph).await;
    store
        .load(&collection, &scope(), &graph)
        .await
        .expect("again");
    let state = store
        .wait_indexed(&collection, Duration::from_secs(120))
        .await
        .expect("a small collection is indexed soon");
    assert!(state.ready);
    assert_eq!(
        usize::try_from(state.points),
        Ok(graph_points(&scope(), &graph).expect("points").len())
    );
    let everyone = reader(&["d_sec", "d_sec2"]);
    let count = |scope: Scope, kind: Kind| {
        let filter = build(&scope, &everyone, &[kind], Vec::new());
        let (store, collection) = (&store, &collection);
        async move {
            store
                .scroll(collection, &filter)
                .await
                .expect("scroll")
                .len()
        }
    };
    assert_eq!(count(scope(), Kind::Relation).await, 8);
    assert_eq!(count(scope(), Kind::Entity).await, 9);
    assert_eq!(count(scope(), Kind::Chunk).await, 5);
    let mut next = scope();
    next.generation = "g2".to_owned();
    assert_eq!(count(next.clone(), Kind::Relation).await, 0);
    store.load(&collection, &next, &graph).await.expect("g2");
    assert_eq!(count(next, Kind::Relation).await, 8);
    assert_eq!(count(scope(), Kind::Relation).await, 8);
    finish(&store, &collection).await;
}
