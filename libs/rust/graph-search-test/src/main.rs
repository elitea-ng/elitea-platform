//! `graph-search-test`: create, load, measure and drop the test collection.
//!
//! ```text
//! graph-search-test create  --qdrant-url URL --collection graphtest_NAME --dimension N
//! graph-search-test load    --qdrant-url URL --collection graphtest_NAME --relations N [--seed S]
//!                           [--dimension N] [--restricted-percent P] [--concurrency K]
//! graph-search-test measure --qdrant-url URL --collection graphtest_NAME --relations N [--seed S]
//!                           [--dimension N] [--restricted-percent P] [--readable-percent P]
//!                           [--clients 8] [--queries 50] [--index-wait-seconds 3600] [--out FILE]
//! graph-search-test drop    --qdrant-url URL --collection graphtest_NAME
//! ```
//!
//! `measure` first waits until Qdrant has indexed what `load` wrote.
//!
//! There is no default address and no default collection: both are given
//! every time, and the collection must start with `graphtest_`. `load` and
//! `measure` must be given the same `--relations`, `--seed`, `--dimension`
//! and `--restricted-percent`: the generator is stateless and recomputes the
//! graph the load wrote.

use std::collections::HashMap;
use std::process::ExitCode;
use std::sync::Arc;
use std::time::Duration;

use elitea_graph_search_test::layout::{Address, TestCollection};
use elitea_graph_search_test::measure::{MeasureConfig, report, run};
use elitea_graph_search_test::search::Config;
use elitea_graph_search_test::store::Store;
use elitea_graph_search_test::synth::{Synth, SynthConfig};
use tokio::task::JoinSet;

const ENTITY_BLOCK: u64 = 500;
const CHUNK_BLOCK: u64 = 100;
/// Points between two progress lines of a load.
const PROGRESS_POINTS: usize = 100_000;

struct Args(HashMap<String, String>);

impl Args {
    fn parse(rest: &[String]) -> Result<Self, String> {
        let mut map = HashMap::new();
        let mut items = rest.iter();
        while let Some(name) = items.next() {
            let name = name
                .strip_prefix("--")
                .ok_or_else(|| format!("expected a --flag, found {name}"))?;
            let value = items
                .next()
                .ok_or_else(|| format!("--{name} needs a value"))?;
            map.insert(name.to_owned(), value.clone());
        }
        Ok(Self(map))
    }

    fn required(&self, name: &str) -> Result<&str, String> {
        self.0
            .get(name)
            .map(String::as_str)
            .ok_or_else(|| format!("--{name} is required"))
    }

    fn number(&self, name: &str, default: Option<u64>) -> Result<u64, String> {
        match (self.0.get(name), default) {
            (Some(text), _) => text
                .parse()
                .map_err(|_| format!("--{name} must be a number, found {text}")),
            (None, Some(value)) => Ok(value),
            (None, None) => Err(format!("--{name} is required")),
        }
    }
}

fn target(args: &Args) -> Result<(Store, TestCollection), String> {
    let address = Address::explicit(args.required("qdrant-url")?).map_err(|e| e.to_string())?;
    let collection =
        TestCollection::new(args.required("collection")?).map_err(|e| e.to_string())?;
    let store = Store::connect(&address).map_err(|e| e.to_string())?;
    Ok((store, collection))
}

fn synth(args: &Args) -> Result<Synth, String> {
    let dimension = usize::try_from(args.number("dimension", Some(128))?)
        .map_err(|_| "--dimension is too large".to_owned())?;
    Ok(Synth::new(SynthConfig {
        relations: args.number("relations", None)?,
        seed: args.number("seed", Some(1))?,
        dimension,
        restricted_percent: args.number("restricted-percent", Some(10))?.min(100),
    }))
}

async fn create(args: &Args) -> Result<(), String> {
    let (store, collection) = target(args)?;
    let dimension = u32::try_from(args.number("dimension", None)?)
        .map_err(|_| "--dimension is too large".to_owned())?;
    store
        .create(&collection, dimension)
        .await
        .map_err(|e| e.to_string())
}

async fn load(args: &Args) -> Result<(), String> {
    let (store, collection) = target(args)?;
    let synth = synth(args)?;
    let scope = synth.scope();
    let dimension = u32::try_from(args.number("dimension", Some(128))?)
        .map_err(|_| "--dimension is too large".to_owned())?;
    store
        .create(&collection, dimension)
        .await
        .map_err(|e| e.to_string())?;
    let concurrency = usize::try_from(args.number("concurrency", Some(4))?)
        .map_err(|_| "--concurrency is too large".to_owned())?
        .max(1);
    let (entities, chunks, relations) = synth.counts();
    eprintln!("loading {entities} entities, {chunks} chunks, {relations} relations");
    let store = Arc::new(store);
    let mut jobs: JoinSet<Result<usize, String>> = JoinSet::new();
    let mut written = 0_usize;
    let blocks = (0..entities)
        .step_by(usize::try_from(ENTITY_BLOCK).unwrap_or(1))
        .map(|first| synth.entity_block(first, ENTITY_BLOCK))
        .chain(
            (0..chunks)
                .step_by(usize::try_from(CHUNK_BLOCK).unwrap_or(1))
                .map(|first| synth.chunk_block(first, CHUNK_BLOCK)),
        );
    for graph in blocks {
        if jobs.len() >= concurrency {
            let before = written / PROGRESS_POINTS;
            written += join_one(&mut jobs).await?;
            if written / PROGRESS_POINTS > before {
                eprintln!("{written} points");
            }
        }
        let (store, collection, scope) = (Arc::clone(&store), collection.clone(), scope.clone());
        jobs.spawn(async move {
            store
                .load(&collection, &scope, &graph)
                .await
                .map_err(|e| e.to_string())
        });
    }
    while !jobs.is_empty() {
        written += join_one(&mut jobs).await?;
    }
    eprintln!("done: {written} points");
    Ok(())
}

async fn join_one(jobs: &mut JoinSet<Result<usize, String>>) -> Result<usize, String> {
    match jobs.join_next().await {
        Some(Ok(result)) => result,
        Some(Err(error)) => Err(error.to_string()),
        None => Ok(0),
    }
}

async fn measure(args: &Args) -> Result<(), String> {
    let (store, collection) = target(args)?;
    let synth = Arc::new(synth(args)?);
    let config = MeasureConfig {
        clients: usize::try_from(args.number("clients", Some(8))?)
            .map_err(|_| "--clients is too large".to_owned())?
            .max(1),
        queries_per_client: args.number("queries", Some(50))?,
        readable_percent: args.number("readable-percent", Some(50))?.min(100),
        search: Config::default(),
    };
    let counts = synth.counts();
    let patience = Duration::from_secs(args.number("index-wait-seconds", Some(3600))?);
    let index = store
        .wait_indexed(&collection, patience)
        .await
        .map_err(|e| e.to_string())?;
    eprintln!("indexed: {index:?}");
    let (result, wall) = run(Arc::new(store), collection, synth, config.clone()).await;
    let text = serde_json::to_string_pretty(&report(&result, &config, counts, wall, index))
        .map_err(|e| e.to_string())?;
    if let Some(path) = args.0.get("out") {
        std::fs::write(path, text).map_err(|e| e.to_string())
    } else {
        println!("{text}");
        Ok(())
    }
}

async fn drop_collection(args: &Args) -> Result<(), String> {
    let (store, collection) = target(args)?;
    store
        .drop_collection(&collection)
        .await
        .map_err(|e| e.to_string())
}

async fn dispatch() -> Result<(), String> {
    let words: Vec<String> = std::env::args().skip(1).collect();
    let (command, rest) = words
        .split_first()
        .ok_or_else(|| "a command is required: create, load, measure or drop".to_owned())?;
    let args = Args::parse(rest)?;
    match command.as_str() {
        "create" => create(&args).await,
        "load" => load(&args).await,
        "measure" => measure(&args).await,
        "drop" => drop_collection(&args).await,
        other => Err(format!("unknown command {other}")),
    }
}

#[tokio::main]
async fn main() -> ExitCode {
    match dispatch().await {
        Ok(()) => ExitCode::SUCCESS,
        Err(message) => {
            eprintln!("error: {message}");
            ExitCode::FAILURE
        }
    }
}
