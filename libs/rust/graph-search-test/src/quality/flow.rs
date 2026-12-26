//! The commands of the `graph-quality` binary.
//!
//! * `corpus`: chunk the documents and count (no model, no Qdrant);
//! * `extract`: read every chunk with the extraction model, into the cache;
//! * `run`: extract (from the cache), resolve, load Qdrant, run the questions;
//! * `drop`: delete the test collection.

use std::collections::BTreeSet;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::{Duration, Instant};

use elitea_graph_extract::prompts;
use elitea_graph_extract::record::Extraction;
use serde_json::json;

use super::Res;
use super::args::Args;
use super::cache::Cache;
use super::chat::{Chat, Params};
use super::corpus::{ChunkRec, Doc, chunk_docs, describe, read_docs};
use super::embed::Embedder;
use super::extract_run::{Failure, Report, extract_all};
use super::graph_build::{self, BuildStats};
use super::progress::Progress;
use super::questions;
use super::run::{Deps, run};
use super::settings::Settings;
use super::tokens;
use crate::layout::{Address, TestCollection};
use crate::store::Store;

/// What every command that calls a model needs.
struct Setup {
    settings: Settings,
    digest: String,
    cache_dir: PathBuf,
    out: PathBuf,
    docs: Vec<Doc>,
    chunks: Vec<ChunkRec>,
    chat: Chat,
    embedder: Embedder,
    progress: Arc<Progress>,
}

fn setup(args: &Args) -> Res<Setup> {
    tokens::check()?;
    let settings_path = args.path("settings")?;
    let (settings, digest) = Settings::read(&settings_path)?;
    let cache_dir = args.path("cache")?;
    let out = args.path("out")?;
    std::fs::create_dir_all(&out).map_err(|e| format!("{}: {e}", out.display()))?;
    std::fs::copy(&settings_path, out.join("settings.json")).map_err(|e| e.to_string())?;
    let docs = read_docs(&args.path("docs")?)?;
    let chunks = chunk_docs(&docs)?;
    let cache = Cache::new(&cache_dir);
    Ok(Setup {
        chat: Chat::new(&settings, cache.clone())?,
        embedder: Embedder::new(&settings, cache)?,
        progress: Arc::new(Progress::new(Some(out.join("progress.json")))),
        settings,
        digest,
        cache_dir,
        out,
        docs,
        chunks,
    })
}

fn write_json(path: &Path, value: &serde_json::Value) -> Res<()> {
    let text = serde_json::to_string_pretty(value).map_err(|e| e.to_string())?;
    std::fs::write(path, text).map_err(|e| format!("{}: {e}", path.display()))
}

/// `corpus`: how many documents, chunks and tokens.
///
/// # Errors
/// A message when a file cannot be read or a document cannot be chunked.
pub fn corpus(args: &Args) -> Res<()> {
    tokens::check()?;
    let docs = read_docs(&args.path("docs")?)?;
    let chunks = chunk_docs(&docs)?;
    let text =
        serde_json::to_string_pretty(&describe(&docs, &chunks)).map_err(|e| e.to_string())?;
    println!("{text}");
    Ok(())
}

async fn extract_step(setup: &Setup) -> Res<(Vec<Extraction>, Report)> {
    let (extractions, failures, report) =
        extract_all(&setup.chat, &setup.settings, &setup.chunks, &setup.progress).await?;
    write_json(
        &setup.out.join("extract-report.json"),
        &serde_json::to_value(&report).map_err(|e| e.to_string())?,
    )?;
    write_json(
        &setup.out.join("extract-failures.json"),
        &serde_json::to_value(&failures).map_err(|e| e.to_string())?,
    )?;
    log_failures(&failures);
    Ok((extractions, report))
}

fn log_failures(failures: &[Failure]) {
    for failure in failures.iter().take(10) {
        eprintln!(
            "chunk {} gave nothing ({}): {}",
            failure.chunk, failure.kind, failure.message
        );
    }
    if failures.len() > 10 {
        eprintln!(
            "... and {} more in extract-failures.json",
            failures.len() - 10
        );
    }
}

/// `extract`: reads every chunk of the corpus, from the cache where it can.
///
/// # Errors
/// A message when a file or a task fails.
pub async fn extract(args: &Args) -> Res<()> {
    let setup = setup(args)?;
    let (_, report) = extract_step(&setup).await?;
    println!(
        "{}",
        serde_json::to_string_pretty(&report).map_err(|e| e.to_string())?
    );
    Ok(())
}

fn uncached_chunks(setup: &Setup) -> usize {
    let params = Params {
        effort: setup.settings.extract_effort.clone(),
        max_tokens: setup.settings.extract_max_tokens,
        temperature: 0.0,
        seed: None,
    };
    setup
        .chunks
        .iter()
        .filter(|c| {
            let prompt = prompts::build(&c.title, &c.text, &[]);
            !setup.chat.cached("extract", &prompt, &params)
        })
        .count()
}

fn target(args: &Args) -> Res<(Store, TestCollection)> {
    let address = Address::explicit(args.required("qdrant-url")?).map_err(|e| e.to_string())?;
    let collection =
        TestCollection::new(args.required("collection")?).map_err(|e| e.to_string())?;
    let store = Store::connect(&address).map_err(|e| e.to_string())?;
    Ok((store, collection))
}

async fn load_spaces(
    setup: &Setup,
    args: &Args,
    store: &Store,
    collection: &TestCollection,
    extractions: &[Extraction],
) -> Res<(
    std::collections::HashMap<String, crate::model::Scope>,
    Vec<BuildStats>,
)> {
    let mut scopes = std::collections::HashMap::new();
    let mut builds = Vec::new();
    for space in ["docs", "musique"] {
        let mut chunks = Vec::new();
        let mut extracted = Vec::new();
        for (chunk, extraction) in setup.chunks.iter().zip(extractions) {
            if chunk.space == space {
                chunks.push(chunk.clone());
                extracted.push(extraction.clone());
            }
        }
        if chunks.is_empty() {
            continue;
        }
        let generation = graph_build::generation(&chunks, &extracted, &setup.settings);
        let marker = setup
            .cache_dir
            .join("loaded")
            .join(format!("{}-{space}-{generation}", collection.as_str()));
        scopes.insert(space.to_owned(), graph_build::scope(space, &generation));
        let there = store.exists(collection).await.map_err(|e| e.to_string())?;
        if marker.exists() && there && !args.has("reload") {
            eprintln!("{space}: generation {generation} is loaded already");
            continue;
        }
        setup.progress.phase(&format!("load-{space}"), 1);
        let stats = graph_build::build(
            &chunks,
            &extracted,
            &setup.embedder,
            &setup.settings,
            store,
            collection,
        )
        .await?;
        if let Some(parent) = marker.parent() {
            std::fs::create_dir_all(parent).map_err(|e| e.to_string())?;
        }
        std::fs::write(&marker, b"loaded").map_err(|e| e.to_string())?;
        write_json(
            &setup.out.join(format!("index-{space}.json")),
            &serde_json::to_value(&stats).map_err(|e| e.to_string())?,
        )?;
        setup.progress.tick(true, 0, 0);
        builds.push(stats);
    }
    if let Err(error) = store
        .wait_indexed(collection, Duration::from_mins(15))
        .await
    {
        eprintln!("warning: {error}");
    }
    Ok((scopes, builds))
}

/// The texts of the chunks of each document.
fn corpus_texts(chunks: &[ChunkRec]) -> std::collections::HashMap<String, Vec<String>> {
    let mut by_doc: std::collections::HashMap<String, Vec<String>> =
        std::collections::HashMap::new();
    for chunk in chunks {
        by_doc
            .entry(chunk.document.clone())
            .or_default()
            .push(chunk.text.clone());
    }
    by_doc
}

/// `run`: the questions through the six variants.
///
/// # Errors
/// A message when a step fails, or when the final split is asked for with
/// settings that are not frozen.
pub async fn run_questions(args: &Args) -> Res<()> {
    let started = Instant::now();
    let setup = setup(args)?;
    let split = args.required("split")?.to_owned();
    let revision = args.optional("revision").unwrap_or("").to_owned();
    if split != "tune" {
        if !setup.settings.frozen {
            return Err("the final split runs only on settings with \"frozen\": true".to_owned());
        }
        if revision.is_empty() {
            return Err(
                "the final split needs --revision, the commit of the frozen settings".to_owned(),
            );
        }
    }
    let ids: Vec<String> = args
        .optional("ids")
        .map(|list| {
            list.split(',')
                .map(|s| s.trim().to_owned())
                .filter(|s| !s.is_empty())
                .collect()
        })
        .unwrap_or_default();
    let all = questions::read(&args.path("questions")?)?;
    let present: BTreeSet<String> = setup.docs.iter().map(|d| d.id.clone()).collect();
    let (chosen, left_out) = questions::select(&all, &split, &ids, &present)?;
    if chosen.is_empty() {
        return Err("no question has all its supporting documents in the corpus".to_owned());
    }
    let missing = uncached_chunks(&setup);
    if missing > 0 && !args.has("allow-extraction") {
        return Err(format!(
            "{missing} chunks are not extracted yet; run `extract` first, or add --allow-extraction"
        ));
    }
    let (extractions, report) = extract_step(&setup).await?;
    let (store, collection) = target(args)?;
    let (scopes, builds) = load_spaces(&setup, args, &store, &collection, &extractions).await?;
    let deps = Deps {
        chat: setup.chat.clone(),
        embedder: setup.embedder.clone(),
        store,
        collection,
        settings: setup.settings.clone(),
        scopes,
        titles: setup
            .docs
            .iter()
            .map(|d| (d.id.clone(), d.title.clone()))
            .collect(),
        corpus: corpus_texts(&setup.chunks),
        progress: Arc::clone(&setup.progress),
    };
    let answers = !args.has("no-answers");
    let (rows, mut summary) = run(&deps, &chosen, answers).await?;
    summary.left_out = left_out;
    let mut lines = String::new();
    for row in &rows {
        lines.push_str(&serde_json::to_string(row).map_err(|e| e.to_string())?);
        lines.push('\n');
    }
    std::fs::write(setup.out.join("results.jsonl"), lines).map_err(|e| e.to_string())?;
    let chat = setup.chat.totals();
    let (embed_requests, embedded) = setup.embedder.totals();
    write_json(
        &setup.out.join("run.json"),
        &json!({
            "name": setup.settings.name,
            "settings_sha256": setup.digest,
            "frozen": setup.settings.frozen,
            "revision": revision,
            "split": split,
            "ids": ids,
            "answers": answers,
            "sample_seed": setup.settings.sample_seed,
            "summary": summary,
            "corpus": describe(&setup.docs, &setup.chunks),
            "extraction": report,
            "builds": builds,
            "chat": {"requests": chat.requests, "cache_hits": chat.cache_hits,
                      "failures": chat.failures, "brakes": chat.brakes},
            "embed": {"requests": embed_requests, "texts": embedded},
            "wall_seconds": started.elapsed().as_secs_f64(),
        }),
    )?;
    println!(
        "{} rows -> {}",
        rows.len(),
        setup.out.join("results.jsonl").display()
    );
    Ok(())
}

/// `drop`: deletes the test collection.
///
/// # Errors
/// A message when Qdrant refuses.
pub async fn drop_collection(args: &Args) -> Res<()> {
    let (store, collection) = target(args)?;
    store
        .drop_collection(&collection)
        .await
        .map_err(|e| e.to_string())
}
