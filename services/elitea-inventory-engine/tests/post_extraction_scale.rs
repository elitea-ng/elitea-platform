//! The steps after the model extraction over a graph of realistic size
//! (#3980): a first source of 30,000 entities, then a second of a few
//! thousand that links into it. The graph is generated here, the same on
//! every run.
//!
//! The profile is a timing, so it is ignored by default; run it in release:
//!
//! ```text
//! cargo test --release --test post_extraction_scale -- --ignored --nocapture
//! ```
//!
//! The bound that fails when a step grows faster than the graph is a step
//! count, not a clock: `communities::centrality`'s tests.

use elitea_engine_core::stream::StopSignal;
use elitea_inventory_engine::communities::{detect, label_and_summarize_with};
use elitea_inventory_engine::extract::{Answer, IdResolver, Tuning};
use elitea_inventory_engine::graph::Graph;
use elitea_inventory_engine::ingest::quality_pass;
use serde_json::{Map, Value, json};
use std::time::Instant;

/// A fixed linear congruential sequence: the graph is the same every run.
struct Sequence(u64);

impl Sequence {
    fn below(&mut self, bound: usize) -> usize {
        self.0 = self
            .0
            .wrapping_mul(6_364_136_223_846_793_005)
            .wrapping_add(1_442_695_040_888_963_407);
        usize::try_from(self.0 >> 33).unwrap_or(0) % bound.max(1)
    }
}

const TYPES: [&str; 6] = [
    "function", "class", "method", "concept", "feature", "service",
];
const RELATIONS: [&str; 5] = ["calls", "uses", "depends_on", "related_to", "references"];

fn properties(source: &str) -> Map<String, Value> {
    let Value::Object(fields) = json!({"source_toolkit": source}) else {
        unreachable!()
    };
    fields
}

/// One source: `files` file nodes of `per_file` entities each (a
/// `contains` edge to each), `cross` relations between its entities, and
/// `links` relations from its entities into `into`. Returns its entities.
fn add_source(
    graph: &mut Graph,
    source: &str,
    shape: (usize, usize, usize, usize),
    into: &[String],
    sequence: &mut Sequence,
) -> Vec<String> {
    let (files, per_file, cross, links) = shape;
    let props = properties(source);
    let mut entities = Vec::with_capacity(files * per_file);
    for file in 0..files {
        let file_id = format!("{source}/file_{file}");
        graph.add_entity(
            &file_id,
            &format!("file_{file}.go"),
            "source_file",
            None,
            None,
        );
        for item in 0..per_file {
            let id = format!("{source}/{file}/{item}");
            let kind = TYPES[sequence.below(TYPES.len())];
            graph.add_entity(
                &id,
                &format!("{source} entity {file} {item}"),
                kind,
                None,
                None,
            );
            graph.add_relation(&file_id, &id, "contains", Some(&props));
            entities.push(id);
        }
    }
    for _ in 0..cross {
        // Mostly near each other (the same or a nearby file), as code is.
        let from = sequence.below(entities.len());
        let span = per_file * 3;
        let to = (from + sequence.below(span)) % entities.len();
        let relation = RELATIONS[sequence.below(RELATIONS.len())];
        graph.add_relation(&entities[from], &entities[to], relation, Some(&props));
    }
    for _ in 0..links {
        let from = &entities[sequence.below(entities.len())];
        let to = &into[sequence.below(into.len())];
        graph.add_relation(from, to, "mentions", Some(&props));
    }
    entities
}

/// The first source alone, and with the second added.
fn graphs() -> (Graph, Graph) {
    let mut sequence = Sequence(3980);
    let mut graph = Graph::new();
    let first = add_source(
        &mut graph,
        "service",
        (600, 50, 5_000, 0),
        &[],
        &mut sequence,
    );
    let alone = graph.clone();
    add_source(
        &mut graph,
        "adrs",
        (55, 60, 1_000, 2_000),
        &first,
        &mut sequence,
    );
    (alone, graph)
}

fn instant(_: String) -> Answer {
    Box::pin(async { Ok("Label".to_owned()) })
}

async fn profile(name: &str, graph: &Graph) {
    println!(
        "{name}: {} nodes, {} edges",
        graph.node_count(),
        graph.edge_count()
    );
    let mut pruned = graph.clone();
    let started = Instant::now();
    quality_pass(&mut pruned);
    println!("  quality pass     {:>9.2?}", started.elapsed());

    let started = Instant::now();
    let resolver = IdResolver::new(graph.nodes().map(|(id, node)| {
        let text = |key: &str| node.get(key).and_then(Value::as_str).unwrap_or_default();
        (id, text("name"), text("type"))
    }));
    // References no lookup holds: the fuzzy match over every name.
    let found = (0..200)
        .filter(|n| resolver.resolve(&format!("unknown widget {n}")).is_some())
        .count();
    println!(
        "  relation resolve {:>9.2?} (200 fuzzy references, {found} found)",
        started.elapsed()
    );

    let started = Instant::now();
    let mut data = detect(graph, 1.0).unwrap_or(Value::Null);
    println!(
        "  communities      {:>9.2?} ({} communities)",
        started.elapsed(),
        data["num_communities"]
    );

    let started = Instant::now();
    let tuning = Tuning {
        parallel_files: 64,
        ..Tuning::default()
    };
    let labelled =
        label_and_summarize_with(instant, &mut data, graph, tuning, &StopSignal::default()).await;
    println!(
        "  label prompts    {:>9.2?} ({labelled:?}, instant model)",
        started.elapsed()
    );
}

#[tokio::test(flavor = "multi_thread")]
#[ignore = "a timing: run in release with --ignored --nocapture"]
async fn profile_the_steps_after_extraction() {
    let (alone, both) = graphs();
    profile("first source", &alone).await;
    profile("both sources", &both).await;
}
