//! Entity resolution, with recorded extractions and a recorded embedder.

use elitea_graph_extract::normalise::name_key;
use elitea_graph_extract::resolve::{Draft, Error, Graph, Options, VectorError, resolve};
use elitea_graph_extract::{Claim, Endpoint, Entity, Extraction, Origin, Relation};
use std::collections::BTreeMap;

fn entity(name: &str, kind: &str, description: &str, document: &str, chunk: &str) -> Entity {
    Entity {
        name: name.to_owned(),
        kind: kind.to_owned(),
        description: description.to_owned(),
        origin: Origin::new(document, chunk),
    }
}

fn end(name: &str, kind: &str) -> Endpoint {
    Endpoint {
        name: name.to_owned(),
        kind: kind.to_owned(),
    }
}

fn relation(
    source: Endpoint,
    target: Endpoint,
    kind: &str,
    weight: f64,
    origin: Origin,
) -> Relation {
    Relation {
        source,
        target,
        kind: kind.to_owned(),
        description: String::new(),
        weight,
        origin,
    }
}

/// The recorded embedder: a vector by the entity text `name (type)`. A text
/// that was not recorded gets its own axis, so it is like nothing else.
fn embedder(recorded: &[(&str, [f32; 4])]) -> impl Fn(&[String]) -> Result<Vec<Vec<f32>>, String> {
    let table: BTreeMap<String, [f32; 4]> = recorded
        .iter()
        .map(|(text, vector)| ((*text).to_owned(), *vector))
        .collect();
    move |texts| {
        texts
            .iter()
            .map(|text| {
                table
                    .get(text)
                    .map(|vector| vector.to_vec())
                    .ok_or_else(|| format!("no recorded vector for {text:?}"))
            })
            .collect()
    }
}

const AXIS_A: [f32; 4] = [1.0, 0.0, 0.0, 0.0];
const AXIS_B: [f32; 4] = [0.0, 1.0, 0.0, 0.0];
const AXIS_C: [f32; 4] = [0.0, 0.0, 1.0, 0.0];

#[test]
fn two_spellings_of_one_entity_merge_by_name_and_type() {
    let extractions = [
        Extraction {
            entities: vec![entity(
                "ACME Corp.",
                "organization",
                "A supplier.",
                "d1",
                "c1",
            )],
            ..Extraction::default()
        },
        Extraction {
            entities: vec![
                entity("acme corp", "organization", "Pays on time.", "d2", "c1"),
                entity("ACME Corp.", "organization", "A supplier.", "d2", "c2"),
            ],
            ..Extraction::default()
        },
    ];
    let graph = resolve(
        &extractions,
        embedder(&[("ACME Corp. (organization)", AXIS_A)]),
        Options::default(),
    )
    .expect("resolved");
    assert_eq!(graph.entities.len(), 1);
    let acme = &graph.entities[0];
    assert_eq!(acme.id, "organization:acme corp");
    assert_eq!(acme.name, "ACME Corp.", "the most used spelling");
    assert_eq!(acme.aliases, vec!["acme corp".to_owned()]);
    assert_eq!(
        acme.descriptions,
        vec!["A supplier.".to_owned(), "Pays on time.".to_owned()]
    );
}

#[test]
fn the_sources_of_a_merged_entity_are_the_union_of_its_parts() {
    let extractions = [
        Extraction {
            entities: vec![entity("PostgreSQL", "technology", "", "docs/a", "c1")],
            ..Extraction::default()
        },
        Extraction {
            entities: vec![
                entity("Postgres", "technology", "", "docs/b", "c7"),
                entity("postgres", "technology", "", "docs/a", "c3"),
            ],
            ..Extraction::default()
        },
    ];
    let embed = embedder(&[
        ("PostgreSQL (technology)", [1.0, 0.1, 0.0, 0.0]),
        ("Postgres (technology)", [1.0, 0.12, 0.0, 0.0]),
    ]);
    let graph = resolve(&extractions, embed, Options::default()).expect("resolved");
    assert_eq!(graph.entities.len(), 1, "{:?}", graph.entities);
    let merged = &graph.entities[0];
    assert_eq!(
        merged.origins,
        vec![
            Origin::new("docs/a", "c1"),
            Origin::new("docs/a", "c3"),
            Origin::new("docs/b", "c7"),
        ]
    );
    let mut spellings = merged.aliases.clone();
    spellings.push(merged.name.clone());
    spellings.sort();
    assert_eq!(spellings, vec!["Postgres", "PostgreSQL", "postgres"]);
}

#[test]
fn similar_names_of_different_things_do_not_merge() {
    let near = [1.0, 0.1, 0.0, 0.0];
    let nearer = [1.0, 0.12, 0.0, 0.0];
    let extractions = [Extraction {
        entities: vec![
            // Same words, different release: the digits tell them apart.
            entity("Release 3.1", "event", "", "d1", "c1"),
            entity("Release 3.2", "event", "", "d1", "c2"),
            // Same name, different type: a person is not a project.
            entity("Mercury", "project", "", "d2", "c1"),
            entity("Mercury", "person", "", "d2", "c2"),
            // Close, but under the threshold.
            entity("Payment Service", "service", "", "d3", "c1"),
            entity("Payment Gateway", "service", "", "d3", "c2"),
            // Tickets that differ in one digit.
            entity("PROJ-123", "ticket", "", "d4", "c1"),
            entity("PROJ-124", "ticket", "", "d4", "c2"),
        ],
        ..Extraction::default()
    }];
    let recorded = [
        ("Release 3.1 (event)", near),
        ("Release 3.2 (event)", nearer),
        ("Mercury (project)", AXIS_B),
        ("Mercury (person)", AXIS_B),
        ("Payment Service (service)", AXIS_A),
        ("Payment Gateway (service)", [0.6, 0.8, 0.0, 0.0]),
        ("PROJ-123 (ticket)", near),
        ("PROJ-124 (ticket)", nearer),
    ];
    let embed = embedder(&recorded);
    let graph = resolve(&extractions, embed, Options::default()).expect("resolved");
    let ids: Vec<&str> = graph.entities.iter().map(|e| e.id.as_str()).collect();
    assert_eq!(
        ids,
        vec![
            "event:release 3 1",
            "event:release 3 2",
            "person:mercury",
            "project:mercury",
            "service:payment gateway",
            "service:payment service",
            "ticket:proj 123",
            "ticket:proj 124",
        ]
    );
}

#[test]
fn a_group_merges_only_when_every_pair_in_it_is_close() {
    // a ~ b and b ~ c, but a !~ c: the chain must not pull a and c together.
    let extractions = [Extraction {
        entities: vec![
            entity("Alpha Node", "service", "", "d", "c1"),
            entity("Alpha Nodes", "service", "", "d", "c2"),
            entity("Alpha Nodez", "service", "", "d", "c3"),
        ],
        ..Extraction::default()
    }];
    let embed = embedder(&[
        ("Alpha Node (service)", [1.0, 0.0, 0.0, 0.0]),
        ("Alpha Nodes (service)", [0.9659, 0.2588, 0.0, 0.0]),
        ("Alpha Nodez (service)", [0.8387, 0.5446, 0.0, 0.0]),
    ]);
    let options = Options { threshold: 0.9 };
    let graph = resolve(&extractions, embed, options).expect("resolved");
    let ids: Vec<&str> = graph.entities.iter().map(|e| e.id.as_str()).collect();
    assert_eq!(
        ids,
        vec!["service:alpha node", "service:alpha nodez"],
        "the closest pair merged first; the far end stayed apart"
    );
    assert_eq!(graph.entities[0].aliases, vec!["Alpha Nodes".to_owned()]);
}

#[test]
fn relations_and_claims_follow_the_merged_entities() {
    let origin_a = Origin::new("d1", "c1");
    let origin_b = Origin::new("d2", "c1");
    let extractions = [
        Extraction {
            entities: vec![
                entity("Checkout Service", "service", "", "d1", "c1"),
                entity("Ledger API", "service", "", "d1", "c1"),
            ],
            relations: vec![relation(
                end("Checkout Service", "service"),
                end("Ledger API", "service"),
                "depends_on",
                0.5,
                origin_a.clone(),
            )],
            claims: vec![Claim {
                text: "Checkout uses the ledger.".to_owned(),
                subject: Some(end("Checkout Service", "service")),
                origin: origin_a.clone(),
            }],
        },
        Extraction {
            entities: vec![
                entity("checkout service", "service", "", "d2", "c1"),
                entity("ledger api", "service", "", "d2", "c1"),
            ],
            relations: vec![
                relation(
                    end("checkout service", "service"),
                    end("ledger api", "service"),
                    "depends_on",
                    1.0,
                    origin_b.clone(),
                ),
                // Both ends are one entity after merging: dropped.
                relation(
                    end("checkout service", "service"),
                    end("Checkout Service", "service"),
                    "uses",
                    0.5,
                    origin_b.clone(),
                ),
            ],
            claims: vec![Claim {
                text: "checkout uses the ledger".to_owned(),
                subject: Some(end("checkout service", "service")),
                origin: origin_b.clone(),
            }],
        },
    ];
    let embed = embedder(&[
        ("Checkout Service (service)", AXIS_A),
        ("Ledger API (service)", AXIS_B),
    ]);
    let graph = resolve(&extractions, embed, Options::default()).expect("resolved");
    assert_eq!(graph.entities.len(), 2);
    assert_eq!(graph.relations.len(), 1);
    let depends = &graph.relations[0];
    assert_eq!(depends.source, "service:checkout service");
    assert_eq!(depends.target, "service:ledger api");
    assert_eq!(depends.origins, vec![origin_a, origin_b]);
    assert_eq!(
        depends.weight.to_bits(),
        1.5_f64.to_bits(),
        "the strongest of each chunk, added"
    );
    assert_eq!(graph.claims.len(), 1);
    assert_eq!(
        graph.claims[0].subject.as_deref(),
        Some("service:checkout service")
    );
    assert_eq!(graph.claims[0].origins.len(), 2);
}

#[test]
fn the_same_input_gives_the_same_output_in_any_order() {
    let all: Vec<Extraction> = ["x", "y", "z", "w"]
        .iter()
        .enumerate()
        .map(|(n, document)| Extraction {
            entities: vec![
                entity(
                    "Alpha Node",
                    "service",
                    &format!("seen {n}"),
                    document,
                    "c1",
                ),
                entity("alpha  node", "service", "", document, "c2"),
                entity("Beta", "team", "", document, "c1"),
            ],
            relations: vec![relation(
                end("Alpha Node", "service"),
                end("Beta", "team"),
                "owned_by",
                0.5,
                Origin::new(*document, "c1"),
            )],
            claims: Vec::new(),
        })
        .collect();
    let embed = || embedder(&[("Alpha Node (service)", AXIS_A), ("Beta (team)", AXIS_C)]);
    let forward = resolve(&all, embed(), Options::default()).expect("resolved");
    let mut reversed = all.clone();
    reversed.reverse();
    let backward = resolve(&reversed, embed(), Options::default()).expect("resolved");
    let again = resolve(&all, embed(), Options::default()).expect("resolved");
    let text = serde_json::to_string(&forward).expect("json");
    assert_eq!(text, serde_json::to_string(&backward).expect("json"));
    assert_eq!(text, serde_json::to_string(&again).expect("json"));
    assert_eq!(forward.entities.len(), 2);
}

#[test]
fn draft_and_finish_give_the_same_graph_as_resolve() {
    let extractions = [Extraction {
        entities: vec![
            entity("Beta", "team", "", "d", "c1"),
            entity("Alpha Node", "service", "", "d", "c1"),
        ],
        ..Extraction::default()
    }];
    let draft = Draft::new(&extractions);
    assert_eq!(
        draft.texts(),
        vec!["Alpha Node (service)".to_owned(), "Beta (team)".to_owned()],
        "sorted by type, then name"
    );
    let vectors = [AXIS_A.to_vec(), AXIS_B.to_vec()];
    let graph = draft
        .finish(&vectors, Options::default())
        .expect("finished");
    let direct = resolve(
        &extractions,
        embedder(&[("Alpha Node (service)", AXIS_A), ("Beta (team)", AXIS_B)]),
        Options::default(),
    )
    .expect("resolved");
    assert_eq!(graph, direct);
}

#[test]
fn vectors_that_do_not_fit_are_refused() {
    let extractions = [Extraction {
        entities: vec![
            entity("A", "team", "", "d", "c1"),
            entity("B", "team", "", "d", "c1"),
        ],
        ..Extraction::default()
    }];
    let draft = Draft::new(&extractions);
    assert_eq!(
        draft.finish(&[AXIS_A.to_vec()], Options::default()),
        Err(VectorError::Count {
            expected: 2,
            got: 1
        })
    );
    assert_eq!(
        draft.finish(&[AXIS_A.to_vec(), vec![1.0]], Options::default()),
        Err(VectorError::Size {
            index: 1,
            expected: 4,
            got: 1
        })
    );
    let failing = |_: &[String]| Err::<Vec<Vec<f32>>, _>("offline".to_owned());
    assert_eq!(
        resolve(&extractions, failing, Options::default()),
        Err(Error::Embedder("offline".to_owned()))
    );
}

#[test]
fn nothing_to_resolve_does_not_call_the_embedder() {
    let never = |_: &[String]| -> Result<Vec<Vec<f32>>, String> { Err("called".to_owned()) };
    assert_eq!(
        resolve(&[], never, Options::default()),
        Ok(Graph::default())
    );
}

#[test]
fn a_zero_vector_and_a_threshold_above_one_merge_nothing() {
    let extractions = [Extraction {
        entities: vec![
            entity("Alpha Node", "service", "", "d", "c1"),
            entity("Alpha Nodes", "service", "", "d", "c2"),
        ],
        ..Extraction::default()
    }];
    let draft = Draft::new(&extractions);
    let zero = [vec![0.0; 4], AXIS_A.to_vec()];
    assert_eq!(
        draft
            .finish(&zero, Options::default())
            .expect("ok")
            .entities
            .len(),
        2
    );
    let same = [AXIS_A.to_vec(), AXIS_A.to_vec()];
    assert_eq!(
        draft
            .finish(&same, Options::default())
            .expect("ok")
            .entities
            .len(),
        1
    );
    let strict = Options { threshold: 1.5 };
    assert_eq!(draft.finish(&same, strict).expect("ok").entities.len(), 2);
}

#[test]
fn name_keys_ignore_case_spacing_and_punctuation() {
    for spelling in [
        "Project Falcon",
        "project-falcon",
        "  PROJECT   FALCON. ",
        "Project_Falcon",
    ] {
        assert_eq!(name_key(spelling), "project falcon", "{spelling:?}");
    }
    assert_eq!(name_key("..."), "");
}
