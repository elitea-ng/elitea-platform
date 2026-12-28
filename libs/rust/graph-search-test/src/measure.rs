//! The latency measurement: several clients, each running the four variants
//! over questions of the generator, against a collection that is already
//! loaded. It reports p50, p95 and p99 per variant and per phase, as JSON.
//!
//! The times are those of the searches only: the questions come from the
//! generator, so no model is called and no embedding is waited for. The
//! pass mark of ADR-0055 Amendment 2 (p95 under 300 ms with 8 clients on a
//! graph of one million relations) is reported per variant as a flag, next
//! to the numbers.

use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::Instant;

use serde_json::{Value, json};

use crate::filter::Reader;
use crate::layout::TestCollection;
use crate::search::{Config, Searcher, Variant};
use crate::store::{IndexState, Store};
use crate::synth::Synth;

/// The pass mark: p95 of a whole search, in microseconds.
pub const P95_PASS_MICROS: u64 = 300_000;

/// How to measure.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct MeasureConfig {
    /// Concurrent clients.
    pub clients: usize,
    /// Questions each client asks (each question runs all four variants).
    pub queries_per_client: u64,
    /// The share of restricted documents the reader may read, in percent.
    pub readable_percent: u64,
    /// The bounds of the searches.
    pub search: Config,
}

/// One timed phase of one search.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Sample {
    /// The variant.
    pub variant: Variant,
    /// The phase.
    pub phase: &'static str,
    /// Microseconds.
    pub micros: u64,
}

/// What the clients found.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Run {
    /// Every timed phase.
    pub samples: Vec<Sample>,
    /// Searches that failed.
    pub errors: u64,
    /// The first failure, if any.
    pub first_error: Option<String>,
}

/// The nearest-rank percentile `p` (1 to 100) of sorted values; 0 for none.
#[must_use]
pub fn percentile(sorted: &[u64], p: u64) -> u64 {
    if sorted.is_empty() {
        return 0;
    }
    let len = u64::try_from(sorted.len()).unwrap_or(u64::MAX);
    let rank = (p.clamp(1, 100) * len).div_ceil(100).clamp(1, len);
    let index = usize::try_from(rank - 1).unwrap_or(0);
    sorted.get(index).copied().unwrap_or(0)
}

/// The samples grouped by variant and phase, each group sorted.
#[must_use]
pub fn group(samples: &[Sample]) -> BTreeMap<(Variant, &'static str), Vec<u64>> {
    let mut groups: BTreeMap<(Variant, &'static str), Vec<u64>> = BTreeMap::new();
    for sample in samples {
        groups
            .entry((sample.variant, sample.phase))
            .or_default()
            .push(sample.micros);
    }
    for values in groups.values_mut() {
        values.sort_unstable();
    }
    groups
}

fn stats(values: &[u64]) -> Value {
    json!({
        "count": values.len(),
        "p50_us": percentile(values, 50),
        "p95_us": percentile(values, 95),
        "p99_us": percentile(values, 99),
        "max_us": values.last().copied().unwrap_or(0),
    })
}

/// The report: the numbers per variant and phase, and what was run.
#[must_use]
pub fn report(
    run: &Run,
    config: &MeasureConfig,
    counts: (u64, u64, u64),
    wall_millis: u64,
    index: IndexState,
) -> Value {
    let groups = group(&run.samples);
    let mut variants = serde_json::Map::new();
    for variant in Variant::ALL {
        let mut phases = serde_json::Map::new();
        for ((v, phase), values) in &groups {
            if *v == variant {
                phases.insert((*phase).to_owned(), stats(values));
            }
        }
        let total = groups
            .get(&(variant, "total"))
            .map_or(0, |v| percentile(v, 95));
        phases.insert(
            "p95_under_300ms".to_owned(),
            json!(total > 0 && total < P95_PASS_MICROS),
        );
        variants.insert(variant.name().to_owned(), Value::Object(phases));
    }
    json!({
        "unit": "microseconds",
        "entities": counts.0,
        "chunks": counts.1,
        "relations": counts.2,
        "clients": config.clients,
        "queries_per_client": config.queries_per_client,
        "readable_percent": config.readable_percent,
        "wall_ms": wall_millis,
        "points": index.points,
        "indexed_vectors": index.indexed_vectors,
        "errors": run.errors,
        "first_error": run.first_error,
        "variants": variants,
    })
}

/// Runs the clients and gathers their samples.
pub async fn run(
    store: Arc<Store>,
    collection: TestCollection,
    synth: Arc<Synth>,
    config: MeasureConfig,
) -> (Run, u64) {
    let started = Instant::now();
    let reader = Arc::new(Reader::new(
        synth.readable_documents(config.readable_percent),
    ));
    let collection = Arc::new(collection);
    let mut handles = Vec::new();
    for client in 0..config.clients {
        let (store, collection, synth, reader, config) = (
            Arc::clone(&store),
            Arc::clone(&collection),
            Arc::clone(&synth),
            Arc::clone(&reader),
            config.clone(),
        );
        let offset = u64::try_from(client).unwrap_or(0) * config.queries_per_client;
        handles.push(tokio::spawn(async move {
            client_loop(&store, &collection, &synth, &reader, &config, offset).await
        }));
    }
    let mut total = Run::default();
    for handle in handles {
        match handle.await {
            Ok(part) => {
                total.samples.extend(part.samples);
                total.errors += part.errors;
                if total.first_error.is_none() {
                    total.first_error = part.first_error;
                }
            }
            Err(error) => {
                total.errors += 1;
                total.first_error.get_or_insert(error.to_string());
            }
        }
    }
    let wall = u64::try_from(started.elapsed().as_millis()).unwrap_or(u64::MAX);
    (total, wall)
}

async fn client_loop(
    store: &Store,
    collection: &TestCollection,
    synth: &Synth,
    reader: &Reader,
    config: &MeasureConfig,
    offset: u64,
) -> Run {
    let scope = synth.scope();
    let searcher = Searcher {
        store,
        collection,
        scope: &scope,
        reader,
        config: &config.search,
    };
    let mut run = Run::default();
    for i in 0..config.queries_per_client {
        let question = synth.question(offset + i);
        let parts = synth.parts(offset + i);
        for variant in Variant::ALL {
            match searcher.run(variant, &question, &parts).await {
                Ok(outcome) => {
                    for (phase, duration) in outcome.timings.0 {
                        run.samples.push(Sample {
                            variant,
                            phase,
                            micros: u64::try_from(duration.as_micros()).unwrap_or(u64::MAX),
                        });
                    }
                }
                Err(error) => {
                    run.errors += 1;
                    run.first_error.get_or_insert(error.to_string());
                }
            }
        }
    }
    run
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample(variant: Variant, phase: &'static str, micros: u64) -> Sample {
        Sample {
            variant,
            phase,
            micros,
        }
    }

    #[test]
    fn the_percentile_is_the_nearest_rank() {
        let values: Vec<u64> = (1..=100).collect();
        assert_eq!(percentile(&values, 50), 50);
        assert_eq!(percentile(&values, 95), 95);
        assert_eq!(percentile(&values, 99), 99);
        assert_eq!(percentile(&values, 100), 100);
        assert_eq!(percentile(&[7], 99), 7);
        assert_eq!(percentile(&[], 50), 0);
        assert_eq!(percentile(&[1, 2, 3, 4], 50), 2);
    }

    #[test]
    fn samples_are_grouped_and_sorted() {
        let samples = [
            sample(Variant::C, "total", 30),
            sample(Variant::C, "total", 10),
            sample(Variant::C, "seed", 5),
            sample(Variant::A, "total", 1),
        ];
        let groups = group(&samples);
        assert_eq!(groups[&(Variant::C, "total")], vec![10, 30]);
        assert_eq!(groups.len(), 3);
    }

    #[test]
    fn the_report_has_every_variant_and_the_pass_flag() {
        let run = Run {
            samples: vec![
                sample(Variant::D, "total", 250_000),
                sample(Variant::D, "hop1", 100_000),
                sample(Variant::C, "total", 400_000),
            ],
            errors: 1,
            first_error: Some("boom".to_owned()),
        };
        let config = MeasureConfig {
            clients: 8,
            queries_per_client: 10,
            readable_percent: 50,
            search: Config::default(),
        };
        let index = IndexState {
            ready: true,
            points: 6,
            indexed_vectors: 5,
        };
        let json = report(&run, &config, (3, 2, 1), 1234, index);
        assert_eq!(json["points"], json!(6));
        assert_eq!(json["indexed_vectors"], json!(5));
        assert_eq!(json["clients"], json!(8));
        assert_eq!(json["errors"], json!(1));
        assert_eq!(json["first_error"], json!("boom"));
        assert_eq!(json["variants"]["D"]["total"]["p95_us"], json!(250_000));
        assert_eq!(json["variants"]["D"]["hop1"]["count"], json!(1));
        assert_eq!(json["variants"]["D"]["p95_under_300ms"], json!(true));
        assert_eq!(json["variants"]["C"]["p95_under_300ms"], json!(false));
        assert_eq!(json["variants"]["A"]["p95_under_300ms"], json!(false));
        for name in ["A", "B", "C", "D"] {
            assert!(json["variants"][name].is_object(), "{name}");
        }
    }
}
