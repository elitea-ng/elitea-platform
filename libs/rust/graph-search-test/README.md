# elitea-graph-search-test

A test tool for graph search on Qdrant (ADR-0055 Amendment 2, Q0.4). Not a
product feature: `publish = false`, no service links it, no image holds it.

## What it protects

* It writes only to a collection whose name starts with `graphtest_`
  (`layout::TestCollection`), and refuses any other name.
* It connects only to an address the caller gives (`layout::Address`): no
  default, no environment variable read by the library.
* It makes no model call. Every embedding (record, question, question part)
  comes from the caller.
* A reader never gets a fact, an entity name or a chunk that derives from a
  restricted document it may not read, at any step.

## Layout

One collection per embedding space, three kinds of point (`kind` payload):

| Point | Text and vector | Refers to |
| --- | --- | --- |
| entity | name, type, description | its chunks (`chunk_ids`) |
| relation | the fact as a sentence | its two entities (`source_id`, `target_id`, `entity_ids`) and its chunks |
| chunk | the chunk text | its document (`document`) |

Ids are UUID v5 over project, namespace, generation, kind and key
(`ids::point_id`), so a load is repeatable and a new generation writes new
points. Every point carries `project` (the tenant index), `namespace`,
`generation`, `kind`, `vis` (the version of the visibility fields) and
`restricted_sources`. Vectors are the product's: a float16 dense vector and
a BM25 sparse vector Qdrant computes from the text; payload indexes on the
six keys the filters name.

## The visibility rule

`restricted_sources` lists the restricted documents a point derives from.
A reader has a set of readable documents. The filter (`filter::build`) is

* `must`: scope, kind, `vis = "1"`;
* `must_not`: `restricted_sources` matches `except: <readable set>`.

On an array, "match except" holds when at least one element is outside the
list, so under `must_not` it holds when all elements are inside: the point is
visible when every restricted source is readable. An empty array is visible.
An empty reader set is written as `is_empty` instead, and a point without
`vis` is never returned. A relation lists the sources of both its entities
too (`Graph::derive_sources`), so a hidden entity hides every fact that
touches it and can be the middle of no path. The unit tests check the filter
against a model of the documented semantics; the integration test
`the_visibility_filter_returns_exactly_the_subset_points` checks all 8 reader
sets against all 7 source sets on a real Qdrant.

## Searches (`search::Searcher`)

* A: hybrid search (dense + BM25, reciprocal rank fusion) over chunks.
* B: the caller splits the question into parts; hybrid per part; fused.
* C, D: hybrid search over entities and relations gives the seeds; one
  filtered read per hop (relations that touch the entities found so far, the
  `facts_per_hop` nearest to the question); one read of the chunks they point
  to; facts and chunks ranked together (`rank`).

## Run

Tests on a Qdrant (the gRPC address; CI uses the service of `ci-vector.yml`):

```bash
cd libs/rust
GRAPH_SEARCH_TEST_QDRANT_URL=http://127.0.0.1:6334 \
  cargo test -p elitea-graph-search-test --all-targets -- --nocapture
```

Without the variable the Qdrant tests print `SKIPPED` and pass; with
`GRAPH_SEARCH_TEST_REQUIRE_QDRANT=1` a missing address is a failure.

The latency of a graph of one million relations, 8 clients (about 1.6 million
points; plan for several GB of memory and disk on the Qdrant):

```bash
cd libs/rust
U=http://127.0.0.1:6334 ; C=graphtest_latency
cargo run --release -p elitea-graph-search-test -- load --qdrant-url $U --collection $C --relations 1000000
cargo run --release -p elitea-graph-search-test -- measure --qdrant-url $U --collection $C --relations 1000000 \
  --clients 8 --queries 50 --out latency.json
cargo run --release -p elitea-graph-search-test -- drop --qdrant-url $U --collection $C
```

or run the workflow `graph-search-latency.yml` by hand. `measure` waits until
Qdrant has finished indexing the loaded points before it starts (up to an
hour, `--index-wait-seconds`); the JSON records `points` and
`indexed_vectors`. It gives p50,
p95 and p99 in microseconds per variant and per phase (`seed`, `hop1`,
`hop2`, `chunks`, `rank`, `search`, `parts`, `fuse`, `total`) and, per
variant, whether the p95 of `total` is under the 300 ms pass mark.

The generator (`synth`) is seeded and stateless, so the graph is streamed in
blocks and never held or written to a file. It does not model real text or
real embeddings; a latency from it says what the layout and the filters cost,
not how good the answers are.

## From the extraction crate

`model` has its own small input types so that this crate does not depend on
`elitea-graph-extract`. A resolved graph converts into them as described in
the module comment of `model.rs`.
