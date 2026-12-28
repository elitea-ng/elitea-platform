//! Ingestion (ADR-0027 P3b): a source's files into the graph.
//!
//! One run reads one source ([`source`]) into the graph of one Inventory
//! toolkit ([`GraphKey`]):
//!
//! 1. take the graph's ingestion lease (one run per graph at a time);
//! 2. mark the source `in_progress`;
//! 3. clone the source's branch head (`elitea-repo-ingest`);
//! 4. select its files as the SDK loader did ([`files`]), and compare
//!    each with the hash the last completed run recorded: an unchanged
//!    file is skipped; a changed or deleted one first loses what it said
//!    ([`Graph::remove_file`]); a new or changed one is read;
//! 5. commit the graph, the new hashes and the `completed` status in one
//!    transaction (`store::sources::complete`). A run that fails or is
//!    stopped before that commits nothing but its `error` status, and the
//!    extraction checkpoints ([`checkpoint`]) of the files it finished: the
//!    next run calls the model only for the others.
//!
//! What a read file contributes: its file node and, for a code file, the
//! symbols and relations its parser found ([`parse`]). The LLM extraction
//! (P3d), communities and embeddings (P3e) add to the same step.

pub mod checkpoint;
pub mod estimate;
pub mod progress;
pub mod source;

// The store-free steps (selection, comparison, parsing, the file nodes, the
// relations, the quality pass) live in the shared core (ADR-0029 decision
// 7), over any `ContentSource`; re-exported so every path in this crate
// stays the same. The functions that took the git `Source` keep that
// signature here and pass its selection on.
pub use elitea_inventory_core::ingest::{
    FileEntities, FileToRead, INCOMPLETE_VERSION, Outcome, SourceSelection, files, ids,
    ingest_documents, parse, quality_pass,
};

use crate::extract;
use crate::graph::Graph;
use crate::store::sources::{Completion, RunCounts, SourceStatus};
use crate::store::{GraphKey, PgGraphStore, StoreError};
use checkpoint::Checkpoints;
use elitea_content_source::ContentSource;
use elitea_content_source::git::GitSource;
use elitea_engine_core::errors::{EngineError, ErrorType};
use elitea_engine_core::stream::{Context, StopSignal};
use elitea_inventory_core::ingest as core;
use elitea_inventory_core::store::GraphStore as _;
use elitea_repo_ingest::IngestSettings;
use progress::{Phase, Progress};
use source::Source;
use sqlx::postgres::PgPool;
use std::collections::{BTreeMap, HashMap};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};

/// Step 4a ([`core::prepare`]) for `source`.
///
/// # Errors
///
/// The source cannot be listed, or a stop was requested.
pub async fn prepare<S: ContentSource>(
    graph: &mut Graph,
    source: &Source,
    documents: &S,
    previous: &BTreeMap<String, String>,
    context: &Context,
) -> Result<(Outcome, Vec<FileToRead>), EngineError> {
    core::prepare(graph, &source.selection(), documents, previous, context).await
}

/// Step 4b ([`core::parse_files`]) for `source`: each file's bytes are
/// dropped once parsed.
///
/// # Errors
///
/// A stop was requested.
pub fn parse_files(
    source: &Source,
    root: &Path,
    to_read: &mut [FileToRead],
    context: &Context,
) -> Result<BTreeMap<String, parse::FileExtraction>, EngineError> {
    core::parse_files(&source.selection(), root, to_read, context)
}

/// Step 4c ([`core::assemble`]) for `source`.
///
/// # Errors
///
/// A stop was requested.
#[allow(clippy::implicit_hasher)]
pub fn assemble(
    graph: &mut Graph,
    source: &Source,
    to_read: &[FileToRead],
    parsed: &BTreeMap<String, parse::FileExtraction>,
    modelled: &HashMap<String, extract::ModelExtraction>,
    outcome: &mut Outcome,
    context: &Context,
) -> Result<(Vec<parse::PendingRelation>, FileEntities), EngineError> {
    core::assemble(
        graph,
        &source.selection(),
        to_read,
        parsed,
        modelled,
        outcome,
        context,
    )
}

/// Step 4 of the run over a checked-out tree, without a model
/// ([`core::ingest_tree`]) for `source`.
///
/// # Errors
///
/// The tree cannot be listed, or a stop was requested.
pub fn ingest_tree(
    graph: &mut Graph,
    source: &Source,
    root: &Path,
    previous: &BTreeMap<String, String>,
    context: &Context,
) -> Result<Outcome, EngineError> {
    core::ingest_tree(graph, &source.selection(), root, previous, context)
}

fn add_parser_relations(
    graph: &mut Graph,
    relations: &[parse::PendingRelation],
    source: &Source,
    outcome: &mut Outcome,
    context: &Context,
) {
    core::add_parser_relations(graph, relations, &source.selection(), outcome, context);
}

/// What a run does beyond reading files.
#[derive(Debug, Clone, Default)]
pub struct RunOptions {
    /// The model stage, community labels; `None` reads files and parses
    /// code only.
    pub model: Option<ModelOptions>,
    /// Entity embeddings, when the toolkit configures a model for them.
    pub embeddings: Option<elitea_model_client::embeddings::EmbeddingClient>,
    /// `full_rebuild`: re-read every document of THIS source, after
    /// forgetting everything it said ([`Graph::remove_source`]); the other
    /// sources of the graph are untouched.
    pub full_rebuild: bool,
    /// The run's live progress (#3924). The model's usage is counted when
    /// the model records into this progress's meter
    /// (`extract::gateway_model_with_usage`).
    pub progress: Progress,
}

/// How a run uses a model.
#[derive(Debug, Clone)]
pub struct ModelOptions {
    pub model: extract::Model,
    /// The extraction model's name: an extraction checkpoint (#3907) is
    /// reused only by a run with the same one.
    pub model_key: String,
    pub tuning: extract::Tuning,
    /// A file shorter than this many lines (or characters) is not sent to
    /// the model (`min_file_lines` 20, `min_file_chars` 300).
    pub min_file_lines: usize,
    pub min_file_chars: usize,
}

impl ModelOptions {
    /// `min_file_lines` of a run (the Python pipeline's).
    pub const MIN_FILE_LINES: usize = 20;
    /// `min_file_chars` of a run (the Python pipeline's).
    pub const MIN_FILE_CHARS: usize = 300;

    /// The Python pipeline's defaults around `model`.
    #[must_use]
    pub fn new(model: extract::Model) -> Self {
        Self {
            model,
            model_key: String::new(),
            tuning: extract::Tuning::default(),
            min_file_lines: Self::MIN_FILE_LINES,
            min_file_chars: Self::MIN_FILE_CHARS,
        }
    }
}

/// The model stage over the files to read: each file not skipped
/// (`extract::skip`) is extracted, up to `parallel_files` at once, and
/// counted in `progress`. With `checkpoints`, a file an earlier attempt
/// kept is not sent to the model (it counts as done), and each extracted
/// file is kept as soon as it is done.
///
/// # Errors
///
/// A stop was requested, or a refusal ends the run
/// ([`extract::halting`]): the files still in flight are dropped.
pub async fn model_files(
    options: &ModelOptions,
    source: &Source,
    read: &ReadFiles<'_>,
    outcome: &mut Outcome,
    progress: &Progress,
    context: &Context,
) -> Result<HashMap<String, extract::ModelExtraction>, EngineError> {
    let ReadFiles {
        to_read,
        parsed,
        checkpoints,
    } = *read;
    let stop = context.stop_signal();
    let semaphore = std::sync::Arc::new(tokio::sync::Semaphore::new(
        options.tuning.parallel_files.max(1),
    ));
    progress.phase(Phase::Extract, 0);
    let mut tasks = tokio::task::JoinSet::new();
    let mut results = HashMap::new();
    let mut versions: HashMap<&str, &str> = HashMap::new();
    for file in to_read {
        if let Some(reason) =
            extract::skip::reason(&file.text, options.min_file_lines, options.min_file_chars)
        {
            tracing::debug!(path = %file.path, %reason, "the model is not asked about this file");
            outcome.model_skipped += 1;
            continue;
        }
        if let Some(kept) = checkpoints.and_then(|c| c.extraction(&file.path)) {
            // Done already: an earlier attempt's checkpoint answered it.
            progress.file_reused();
            results.insert(file.path.clone(), kept);
            continue;
        }
        versions.insert(file.path.as_str(), file.hash.as_str());
        let parser_names: std::collections::HashSet<String> = parsed
            .get(&file.path)
            .map(|p| p.entities.iter().map(|e| e.name.to_lowercase()).collect())
            .unwrap_or_default();
        let (model, tuning, stop, semaphore, progress) = (
            options.model.clone(),
            options.tuning,
            stop.clone(),
            std::sync::Arc::clone(&semaphore),
            progress.clone(),
        );
        let (path, text) = (file.path.clone(), file.text.clone());
        let (hash, toolkit) = (file.hash.clone(), source.name.clone());
        tasks.spawn(async move {
            let _permit = semaphore.acquire().await;
            progress.file_started(&path);
            let input = extract::FileInput {
                path: &path,
                text: &text,
                content_hash: &hash,
                source_toolkit: &toolkit,
                parser_names: &parser_names,
            };
            let extraction = extract::extract_file(&model, &input, tuning, &stop).await;
            (path, extraction)
        });
    }
    if let Some(reused) = checkpoints.map(Checkpoints::reused).filter(|n| *n > 0) {
        context.thinking(format!(
            "[extract] ♻️ Reused the extraction of {reused} files an earlier attempt finished"
        ));
    }
    // The files an earlier attempt finished count as done already.
    progress.set_total(tasks.len() + checkpoints.map_or(0, Checkpoints::reused));
    let finished = Extracted {
        checkpoints,
        versions: &versions,
        progress,
        context,
    };
    finished.collect(tasks, results).await
}

/// A model task's result: the file, and its extraction.
type Extraction = (String, Result<extract::ModelExtraction, EngineError>);

/// Where the model stage's finished files go ([`model_files`]).
struct Extracted<'a> {
    checkpoints: Option<&'a Checkpoints>,
    /// The version each file sent to the model was read at.
    versions: &'a HashMap<&'a str, &'a str>,
    progress: &'a Progress,
    context: &'a Context,
}

impl Extracted<'_> {
    /// Join the model tasks into `results`, keeping each file's checkpoint
    /// as soon as it is done. At the first stop or refusal the files in
    /// flight are aborted, and the ones that had already finished are still
    /// kept before the error is returned.
    async fn collect(
        &self,
        mut tasks: tokio::task::JoinSet<Extraction>,
        mut results: HashMap<String, extract::ModelExtraction>,
    ) -> Result<HashMap<String, extract::ModelExtraction>, EngineError> {
        let total = tasks.len();
        let mut done = 0usize;
        let mut ended: Option<EngineError> = None;
        while let Some(joined) = tasks.join_next().await {
            let (path, extraction) = match joined {
                Ok(finished) => finished,
                Err(join) if join.is_cancelled() && ended.is_some() => continue,
                Err(join) => {
                    return Err(EngineError::new(
                        ErrorType::Runtime,
                        format!("a model task ended abnormally ({join})"),
                    ));
                }
            };
            let extraction = match extraction {
                Ok(extraction) => extraction,
                Err(error) => {
                    if ended.is_none() {
                        tasks.abort_all();
                        ended = Some(error);
                    }
                    continue;
                }
            };
            self.progress
                .file_finished(&path, extraction.failed_chunks > 0);
            // Kept as soon as the file is done: a run stopped after this
            // does not pay for the file again.
            if let (Some(checkpoints), Some(version)) =
                (self.checkpoints, self.versions.get(path.as_str()))
            {
                checkpoints
                    .keep_extraction(&path, version, &extraction)
                    .await;
            }
            if ended.is_some() {
                continue;
            }
            results.insert(path, extraction);
            done += 1;
            if done.is_multiple_of(10) || done == total {
                self.context.thinking(format!(
                    "[extract] 🤖 Model extraction: {done}/{total} files"
                ));
            }
        }
        match ended {
            Some(error) => Err(error),
            None => Ok(results),
        }
    }
}

/// What the model relation step gave.
#[derive(Debug, Default)]
pub struct ModelRelations {
    pub relations: Vec<parse::PendingRelation>,
    /// The files whose relations were not read: the call failed for a
    /// passing reason, or a refusal ([`Self::halted`]) stopped the step
    /// before them. Each is recorded as incomplete (#3925).
    pub unread: Vec<String>,
    /// The files whose relation answer was unusable after every retry for a
    /// lasting reason (not JSON, the wrong form, a refused request): they
    /// give no relation and are not read again, but the run counts and
    /// reports them ([`Outcome::unreadable_model_answers`]).
    pub unreadable: usize,
    /// Items of the relation answers that were not of the form asked for
    /// and were left out ([`Outcome::dropped_model_items`]).
    pub dropped: usize,
    /// The refusal that stopped the step ([`extract::halting`]); the
    /// relations read before it are kept.
    pub halted: Option<EngineError>,
}

/// The ids of every entity of `graph`, by name and type
/// ([`extract::IdResolver`]).
fn graph_resolver(graph: &Graph) -> extract::IdResolver {
    extract::IdResolver::new(graph.nodes().map(|(id, node)| {
        let text = |key: &str| {
            node.get(key)
                .and_then(serde_json::Value::as_str)
                .unwrap_or_default()
        };
        (id, text("name"), text("type"))
    }))
}

/// The model relation step: each file with two or more entities this run
/// is read once more for the relations between them, resolved against the
/// whole graph, and counted in `progress`. With `checkpoints`, an answer
/// an earlier attempt kept to the same prompt is resolved instead of asked
/// again (the file counts as done), and each new answer is kept.
///
/// # Errors
///
/// A stop was requested.
pub async fn model_relations(
    options: &ModelOptions,
    graph: &Graph,
    to_read: &[FileToRead],
    per_file: &FileEntities,
    checkpoints: Option<&Checkpoints>,
    progress: &Progress,
    context: &Context,
) -> Result<ModelRelations, EngineError> {
    let resolver = graph_resolver(graph);
    let stop = context.stop_signal();
    let semaphore = std::sync::Arc::new(tokio::sync::Semaphore::new(
        options.tuning.parallel_files.max(1),
    ));
    progress.phase(Phase::Relations, 0);
    let mut tasks = tokio::task::JoinSet::new();
    let mut by_file: BTreeMap<String, Vec<parse::PendingRelation>> = BTreeMap::new();
    let mut asked: HashMap<&str, (&str, String)> = HashMap::new();
    let mut pending = std::collections::BTreeSet::new();
    let mut reused = 0usize;
    let mut unreadable = 0usize;
    let mut dropped = 0usize;
    for file in to_read {
        let Some(entities) = per_file.get(&file.path).filter(|e| e.len() >= 2) else {
            continue;
        };
        let Some(prompt) = extract::relation_prompt(&file.text, entities) else {
            continue;
        };
        let prompt_hash = files::content_hash(&prompt);
        if let Some(answer) = checkpoints.and_then(|c| c.relations(&file.path, &prompt_hash)) {
            // Done already: an earlier attempt's answer is resolved again.
            progress.file_reused();
            reused += 1;
            by_file.insert(
                file.path.clone(),
                extract::resolve_relations(&answer, &file.path, &resolver),
            );
            continue;
        }
        pending.insert(file.path.clone());
        asked.insert(file.path.as_str(), (file.hash.as_str(), prompt_hash));
        let (model, tuning, stop, semaphore, progress) = (
            options.model.clone(),
            options.tuning,
            stop.clone(),
            std::sync::Arc::clone(&semaphore),
            progress.clone(),
        );
        let path = file.path.clone();
        tasks.spawn(async move {
            let _permit = semaphore.acquire().await;
            progress.file_started(&path);
            let answer = extract::ask_relations(&model, &prompt, tuning, &stop).await;
            (path, answer)
        });
    }
    progress.set_total(tasks.len() + reused);
    let mut halted = None;
    while let Some(joined) = tasks.join_next().await {
        let (path, answer) = match joined {
            Ok(done) => done,
            // Aborted below, after a refusal: the file stays unread.
            Err(join) if join.is_cancelled() => continue,
            Err(join) => {
                return Err(EngineError::new(
                    ErrorType::Runtime,
                    format!("a model task ended abnormally ({join})"),
                ));
            }
        };
        match answer {
            Ok(extract::RelationAnswer::Answered(answer, left_out)) => {
                dropped += left_out;
                progress.file_finished(&path, false);
                pending.remove(&path);
                if let (Some(checkpoints), Some((version, prompt_hash))) =
                    (checkpoints, asked.get(path.as_str()))
                {
                    checkpoints
                        .keep_relations(&path, version, prompt_hash, &answer)
                        .await;
                }
                let relations = extract::resolve_relations(&answer, &path, &resolver);
                by_file.insert(path, relations);
            }
            // A lasting failure: no relation, as in Python, and nothing is
            // kept of it. The run counts it and says so.
            Ok(extract::RelationAnswer::Nothing(reason)) => {
                tracing::warn!(%path, %reason, "the model gave no usable relations for the file; they are left out and the file is not read again");
                unreadable += 1;
                progress.file_finished(&path, false);
                pending.remove(&path);
            }
            // A passing failure: the file stays unread, and is counted as
            // failed.
            Ok(extract::RelationAnswer::Unread(reason)) => {
                tracing::warn!(%path, %reason, "the model relation step failed after every retry; the next run reads the file again");
                progress.file_finished(&path, true);
            }
            Err(error) if error == EngineError::cancelled() => return Err(error),
            Err(error) => {
                // A refusal (extract::halting): every other call gets the
                // same answer.
                if halted.is_none() {
                    tasks.abort_all();
                    halted = Some(error);
                }
            }
        }
    }
    Ok(ModelRelations {
        relations: by_file.into_values().flatten().collect(),
        unread: pending.into_iter().collect(),
        unreadable,
        dropped,
        halted,
    })
}

/// Where one run (or one investigation's checkout) clones, removed when it
/// drops.
#[derive(Debug)]
pub struct JobScratch(PathBuf);

impl Drop for JobScratch {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.0);
    }
}

pub(crate) fn store_error(error: &StoreError) -> EngineError {
    if let StoreError::Deleted(message) = error {
        // The toolkit was deleted (the lease's fence): not a store failure,
        // a refusal, and the host reads the code.
        return EngineError::new(ErrorType::Runtime, message.clone())
            .with_code(elitea_engine_core::errors::codes::TOOLKIT_DELETED);
    }
    if let StoreError::Contended(message) = error {
        return EngineError::new(ErrorType::Runtime, message.clone())
            .with_code(elitea_engine_core::errors::codes::BUSY);
    }
    EngineError::new(
        ErrorType::Runtime,
        format!("the graph store failed: {error}"),
    )
}

/// The read files a run builds from: their text, what the parser found,
/// and what earlier attempts extracted.
#[derive(Debug, Clone, Copy)]
pub struct ReadFiles<'a> {
    pub to_read: &'a [FileToRead],
    pub parsed: &'a BTreeMap<String, parse::FileExtraction>,
    /// The extraction checkpoints (#3907); `None` reads every file.
    pub checkpoints: Option<&'a Checkpoints>,
}

/// Steps 4c onwards over the read files: the model stage, the graph's
/// nodes, the parser and model relations, the quality pass.
///
/// `Ok(Some(refusal))`: a refusal ([`extract::halting`]) came after every
/// file was read, in the relation step, the community labels or the
/// embeddings. The steps after it were skipped (communities are detected
/// without labels); what the run read is still committed, then the run
/// fails with the refusal (#3925).
///
/// # Errors
///
/// A stop, a refusal during the file extraction, or a failed step.
async fn build(
    graph: &mut Graph,
    source: &Source,
    read: &ReadFiles<'_>,
    outcome: &mut Outcome,
    options: &RunOptions,
    context: &Context,
) -> Result<Option<EngineError>, EngineError> {
    let ReadFiles {
        to_read,
        parsed,
        checkpoints,
    } = *read;
    let progress = &options.progress;
    let model = options.model.as_ref();
    let modelled = match model {
        Some(options) => model_files(options, source, read, outcome, progress, context).await?,
        None => HashMap::new(),
    };
    let (relations, per_file) =
        assemble(graph, source, to_read, parsed, &modelled, outcome, context)?;
    add_parser_relations(graph, &relations, source, outcome, context);
    let mut halted = None;
    if let Some(options) = model {
        context.thinking(format!(
            "[relations] 🔗 Extracting semantic relations from {} files...",
            per_file.values().filter(|e| e.len() >= 2).count()
        ));
        let found = model_relations(
            options,
            graph,
            to_read,
            &per_file,
            checkpoints,
            progress,
            context,
        )
        .await?;
        outcome.relations_added +=
            parse::add_relations(graph, &found.relations, &source.name, "llm");
        for path in &found.unread {
            outcome.mark_incomplete(path);
        }
        outcome.unreadable_model_answers += found.unreadable;
        outcome.dropped_model_items += found.dropped;
        halted = found.halted;
    }
    progress.phase(Phase::Quality, 0);
    let pruned = quality_pass(graph);
    outcome.pruned_edges += pruned;
    if pruned > 0 {
        context.thinking(format!(
            "[quality] 🧹 Quality pass: pruned {pruned} low-quality edges"
        ));
    }
    context.checkpoint()?;
    let labeller = model.filter(|_| halted.is_none());
    if let Some(refused) = communities(graph, labeller, outcome, progress, context).await? {
        halted = Some(refused);
    }
    if let Some(client) = options.embeddings.as_ref().filter(|_| halted.is_none()) {
        progress.phase(Phase::Embeddings, 0);
        context.thinking("[embeddings] 🧮 Generating entity embeddings...".to_owned());
        let embedded = crate::embed::embed_graph(
            graph,
            client,
            &crate::clock::now_iso(),
            &context.stop_signal(),
        )
        .await;
        match embedded {
            Ok(count) => {
                outcome.embeddings_generated = count;
                context.thinking(format!(
                    "[embeddings] ✅ Generated embeddings for {count} entities"
                ));
            }
            // The graph is unchanged by a failed embedding call; the next
            // run embeds every entity that has no vector yet.
            Err(error) => match extract::halting(&error) {
                Some(refused) => halted = Some(refused),
                None => return Err(error),
            },
        }
    }
    Ok(halted)
}

/// `_run_community_detection`: Leiden over the whole graph (10 nodes or
/// more), labelled and summarised by the model when there is one.
/// `Ok(Some(refusal))`: the labelling was refused ([`extract::halting`]);
/// the communities keep the labels set before it.
async fn communities(
    graph: &mut Graph,
    model: Option<&ModelOptions>,
    outcome: &mut Outcome,
    progress: &Progress,
    context: &Context,
) -> Result<Option<EngineError>, EngineError> {
    progress.phase(Phase::Communities, 0);
    context.thinking("[communities] 🔍 Detecting communities...".to_owned());
    let Some(mut data) = crate::communities::detect(graph, 1.0) else {
        return Ok(None);
    };
    let count = data
        .get("num_communities")
        .and_then(serde_json::Value::as_u64)
        .unwrap_or(0);
    let modularity = data
        .get("modularity")
        .and_then(serde_json::Value::as_f64)
        .unwrap_or(0.0);
    context.thinking(format!(
        "[communities] 🏘️ Detected {count} communities (modularity={modularity:.3})"
    ));
    let mut halted = None;
    if let Some(options) = model.filter(|_| count > 0) {
        progress.phase(Phase::Labels, 0);
        context.thinking(format!(
            "[communities] 🏷️ Generating labels for {count} communities..."
        ));
        // The answers an earlier run got for the same prompts (#3980).
        let earlier = graph
            .metadata
            .get(crate::communities::ANSWERS_KEY)
            .and_then(serde_json::Value::as_object)
            .cloned()
            .unwrap_or_default();
        let labelled = crate::communities::label_and_summarize(
            &options.model,
            &mut data,
            graph,
            &earlier,
            &options.model_key,
            options.tuning,
            &context.stop_signal(),
        )
        .await;
        match labelled {
            Ok(labelled) => {
                if labelled.reused > 0 {
                    context.thinking(format!(
                        "[communities] ♻️ Kept the labels of {} unchanged communities",
                        labelled.reused
                    ));
                }
                graph.metadata.insert(
                    crate::communities::ANSWERS_KEY.to_owned(),
                    serde_json::Value::Object(labelled.answers),
                );
            }
            Err(error) => match extract::halting(&error) {
                Some(refused) => halted = Some(refused),
                None => return Err(error),
            },
        }
    }
    outcome.communities = usize::try_from(count).unwrap_or(usize::MAX);
    graph.set_community_data(data);
    Ok(halted)
}

/// One whole run (steps 1–5) of `source` into the graph `key`.
///
/// # Errors
///
/// Another run holds the graph; the clone is refused or fails; the store
/// fails; or a stop was requested. Any error after step 2 is also
/// recorded as the source's `error` status.
pub async fn run(
    pool: &PgPool,
    key: GraphKey,
    source: &Source,
    settings: &IngestSettings,
    options: &RunOptions,
    context: &Context,
) -> Result<Outcome, EngineError> {
    run_in(
        &PgGraphStore::new(pool.clone()),
        key,
        source,
        settings,
        options,
        context,
    )
    .await
}

/// [`run`] into `graphs`, which carries the invocation's vector access (the
/// completed graph's entity vectors are published through it).
///
/// # Errors
///
/// See [`run`].
pub async fn run_in(
    graphs: &PgGraphStore,
    key: GraphKey,
    source: &Source,
    settings: &IngestSettings,
    options: &RunOptions,
    context: &Context,
) -> Result<Outcome, EngineError> {
    // Every store access of a run goes through the `GraphStore` trait.
    // The lease is also the deletion fence: a toolkit deleted meanwhile is
    // refused here (`code: toolkit_deleted`), before anything is written.
    let Some(lease) = graphs.lease(key).await.map_err(|e| store_error(&e))? else {
        return Err(EngineError::new(
            ErrorType::Runtime,
            "another ingestion of this Inventory toolkit is running; wait for it to finish",
        )
        .with_code(elitea_engine_core::errors::codes::BUSY));
    };
    let status = SourceStatus {
        toolkit_id: source.status_key(),
        toolkit_name: source.name.clone(),
        toolkit_type: source.kind.name().to_owned(),
        branch: Some(source.active_branch()),
    };
    // `full_rebuild` does NOT delete anything here: a rebuild that fails
    // or is stopped must leave the previous graph readable, as every other
    // failed run does. run_started removes the source's contributions from
    // the loaded graph in memory instead, and the commit replaces the graph
    // and the source's state in one transaction. MEASURED: deleting up
    // front, a rebuild stopped 45 s in left the toolkit with no graph at
    // all. The rebuild is scoped to the source run_ingestion names: Python
    // deleted the whole graph.json, every other source's entities,
    // relations and state with it.
    graphs
        .start(key, &status)
        .await
        .map_err(|e| store_error(&e))?;
    // The live progress (#3924): written to the status row every few
    // seconds until the run ends (the reporter drops with this frame).
    let reporter = options
        .progress
        .report(graphs.pool().clone(), key, status.toolkit_id.clone());
    let outcome = run_started(graphs, key, source, settings, options, context).await;
    drop(reporter);
    if let Err(error) = &outcome {
        // The run's own error is what the caller sees; a failure to record
        // it as well is only logged.
        if let Err(store) = graphs.fail(key, &status.toolkit_id, &error.message).await {
            tracing::warn!(%store, "the failed ingestion's status was not recorded");
        }
    }
    // Released before the run is reported as ended: a dropped lease is free
    // only once the server notices the closed connection, and a run started
    // right after this one would be refused as busy.
    if let Err(store) = lease.release().await {
        tracing::warn!(%store, "the ingestion lease was not unlocked; its connection is closed");
    }
    outcome
}

/// Step 3: the shallow clone, into a scratch directory removed when the
/// returned guard drops; a stop interrupts it.
async fn clone(
    settings: &IngestSettings,
    repo_config: &serde_json::Value,
    key: GraphKey,
    source: &Source,
    context: &Context,
) -> Result<(JobScratch, elitea_repo_ingest::ClonedRepository), EngineError> {
    context.thinking(format!("[fetch] Cloning {}", source.active_branch()));
    let cloned = clone_stopping(settings, repo_config, key, source, &context.stop_signal()).await?;
    context.checkpoint()?;
    Ok(cloned)
}

/// The clone of [`clone`], stopped by `stop`: a GitHub App source's
/// installation token (#3886), the allowlist and the clone limits, into a
/// scratch directory the returned guard removes.
async fn clone_stopping(
    settings: &IngestSettings,
    repo_config: &serde_json::Value,
    key: GraphKey,
    source: &Source,
    stop: &StopSignal,
) -> Result<(JobScratch, elitea_repo_ingest::ClonedRepository), EngineError> {
    // A GitHub App source clones with an installation token (#3886); a stop
    // ends the wait for GitHub.
    let prepared = source::github_app::clone_config(
        source,
        repo_config,
        &settings.git_allowlist,
        settings.limits.clone_timeout,
    );
    let config = tokio::select! {
        config = prepared => config?,
        () = stop.stopped() => return Err(EngineError::cancelled()),
    };
    let scratch = JobScratch(settings.scratch_path.join(format!(
        "inventory-{}-{}-{}",
        key.project_id,
        key.application_id,
        uuid_like()
    )));
    std::fs::create_dir_all(&scratch.0).map_err(|error| {
        EngineError::new(
            ErrorType::Runtime,
            format!("the scratch directory cannot be created: {error}"),
        )
    })?;
    let cancel = Arc::new(AtomicBool::new(false));
    let watcher = {
        let cancel = Arc::clone(&cancel);
        let stop = stop.clone();
        tokio::spawn(async move {
            stop.stopped().await;
            cancel.store(true, Ordering::Release);
        })
    };
    // Dropped with this future too (a read's timeout drops a file read's
    // clone, #3974): the clone is told to stop and the watcher ends.
    let _cancel_on_drop = CancelOnDrop {
        cancel: Arc::clone(&cancel),
        watcher,
    };
    let cloned =
        elitea_repo_ingest::ingest(config.repo_config(), settings, &scratch.0, cancel).await;
    let cloned = cloned.map_err(|error| config.explain(error))?;
    if stop.is_requested() {
        return Err(EngineError::cancelled());
    }
    Ok((scratch, cloned))
}

/// Ends a clone's stop watcher, and cancels the clone, when the clone's
/// future ends or is dropped. Setting the flag after a finished clone is a
/// no-op.
struct CancelOnDrop {
    cancel: Arc<AtomicBool>,
    watcher: tokio::task::JoinHandle<()>,
}

impl Drop for CancelOnDrop {
    fn drop(&mut self) {
        self.cancel.store(true, Ordering::Release);
        self.watcher.abort();
    }
}

/// A checkout of `source` for one investigation's file reads (#3974): the
/// clone a run makes, through the same credential path (a GitHub App's
/// installation token included), allowlist and limits. The returned guard
/// removes the checkout when it drops; nothing of it outlives the
/// investigation.
///
/// # Errors
///
/// The source maps to no clone, or the clone is refused or fails; a stop.
pub async fn checkout(
    settings: &IngestSettings,
    source: &Source,
    key: GraphKey,
    stop: &StopSignal,
) -> Result<(JobScratch, PathBuf), EngineError> {
    let repo_config = source.repo_config()?;
    let (scratch, cloned) = clone_stopping(settings, &repo_config, key, source, stop).await?;
    Ok((scratch, cloned.path))
}

/// What earlier attempts of `source` already extracted (#3907), for a run
/// with a model. A `full_rebuild` reads only what its own attempts wrote.
async fn open_checkpoints(
    graphs: &PgGraphStore,
    key: GraphKey,
    source: &Source,
    options: &RunOptions,
    to_read: &[FileToRead],
) -> Option<Checkpoints> {
    let model = options.model.as_ref()?;
    Some(
        Checkpoints::open(
            graphs.pool(),
            key,
            &source.name,
            &model.model_key,
            options.full_rebuild,
            to_read,
        )
        .await,
    )
}

async fn run_started(
    graphs: &PgGraphStore,
    key: GraphKey,
    source: &Source,
    settings: &IngestSettings,
    options: &RunOptions,
    context: &Context,
) -> Result<Outcome, EngineError> {
    let progress = &options.progress;
    let repo_config = source.repo_config()?;
    context.thinking(format!(
        "Ingesting from {} source {}",
        source.kind.name(),
        source.name
    ));
    let mut graph = graphs
        .load(key)
        .await
        .map_err(|e| store_error(&e))?
        .map(|(graph, _)| graph)
        .unwrap_or_default();
    let previous = if options.full_rebuild {
        // Forget what this source said (its citations, the entities only it
        // cited, its contribution to every relation) and read every document
        // again. Nothing is committed until the run completes.
        graph.remove_source(&source.name);
        BTreeMap::new()
    } else {
        graphs
            .document_versions(key, &source.name)
            .await
            .map_err(|e| store_error(&e))?
    };

    progress.phase(Phase::Clone, 0);
    let (_scratch, cloned) = clone(settings, &repo_config, key, source, context).await?;

    let tree = cloned.path.clone();
    let checkout = GitSource::new(&tree);
    progress.phase(Phase::Select, 0);
    let (outcome, to_read) = prepare(&mut graph, source, &checkout, &previous, context).await?;
    // The parsers run as one blocking batch and report no file as done, so
    // the step is not counted by file: a total would sit at 0 of N (#3924).
    progress.phase(Phase::Parse, 0);
    let source_for_tree = source.clone();
    let context_for_tree = context.clone();
    let (to_read, parsed) = tokio::task::spawn_blocking(move || {
        let mut to_read = to_read;
        let parsed = parse_files(&source_for_tree, &tree, &mut to_read, &context_for_tree);
        (to_read, parsed)
    })
    .await
    .map_err(|join| {
        EngineError::new(
            ErrorType::Runtime,
            format!("the ingestion task ended abnormally ({join})"),
        )
    })?;
    let parsed = parsed?;
    let mut outcome = outcome;
    context.checkpoint()?;

    let checkpoints = open_checkpoints(graphs, key, source, options, &to_read).await;
    let read = ReadFiles {
        to_read: &to_read,
        parsed: &parsed,
        checkpoints: checkpoints.as_ref(),
    };
    let halted = build(&mut graph, source, &read, &mut outcome, options, context).await?;
    progress.phase(Phase::Commit, 0);

    // What the source status records: what the stored graph holds of the
    // source. Python's sources_status.json recorded this run's add calls
    // (merged duplicates, re-found relations and pruned edges included),
    // so the status disagreed with get_stats on the same graph.
    (outcome.entities_stored, outcome.relations_stored) = graph.source_counts(&source.name);
    let counts = RunCounts {
        entities: i64::try_from(outcome.entities_stored).unwrap_or(i64::MAX),
        relations: i64::try_from(outcome.relations_stored).unwrap_or(i64::MAX),
        documents: i64::try_from(outcome.documents_processed).unwrap_or(i64::MAX),
    };
    let toolkit_id = source.status_key();
    let completion = Completion {
        toolkit_id: &toolkit_id,
        source_name: &source.name,
        documents: &outcome.documents,
        counts,
        commit_sha: Some(cloned.identity.commit()),
    };
    // A rebuild commits as any run does: the graph, and this source's
    // documents (all replaced) and status.
    // The warning (files the model read only in part, #3925) is committed
    // with the run, on its `completed` status.
    let warning = incomplete_warning(&outcome);
    match &warning {
        Some(warning) => {
            graphs
                .complete_with_warning(key, &graph, &completion, warning)
                .await
        }
        None => graphs.complete(key, &graph, &completion).await,
    }
    .map_err(|e| store_error(&e))?;
    if let Some(warning) = &warning {
        context.thinking(format!("[complete] ⚠️ {warning}"));
    }
    if let Some(refused) = halted {
        // A refusal after every file was read: what the run read is
        // committed above, and the run still fails, saying so.
        return Err(extract::halted_after_commit(&refused));
    }
    context.thinking(format!(
        "[complete] {} files read, {} unchanged, {} removed",
        outcome.documents_processed, outcome.unchanged, outcome.removed_files
    ));
    Ok(outcome)
}

/// What a completed run says about the files the model read only in part
/// (#3925) and the model answers it left out; `None` when there are none.
///
/// A model answer is left out when it stays unusable after every retry for
/// a lasting reason: text that is not JSON, JSON of the wrong form, or a
/// refused request. The file is not read again until it changes, so the
/// warning says how many there are.
#[must_use]
pub fn incomplete_warning(outcome: &Outcome) -> Option<String> {
    let files = outcome.failed_model_files;
    let left_out = outcome.unreadable_model_answers;
    let items = outcome.dropped_model_items;
    if files == 0 && left_out == 0 && items == 0 {
        return None;
    }
    let mut parts = Vec::new();
    if files > 0 {
        let (file_word, them) = if files == 1 {
            ("file", "it")
        } else {
            ("files", "them")
        };
        parts.push(format!(
            "Completed with {files} {file_word} failed: the model failed on part of {them} after every retry. The next run reads {them} again."
        ));
    } else {
        parts.push("Completed with a warning.".to_owned());
    }
    if left_out > 0 {
        parts.push(format!(
            "Model answers left out: {left_out}. They came back as text that is not JSON, in the wrong form, or refused, after every retry. They are not read again until the file changes or a full rebuild runs. A chunk the model failed on for a passing reason is counted under files failed, not here."
        ));
    }
    if items > 0 {
        parts.push(format!(
            "Items left out: {items}. They were in answers that were used, but were not in the form asked for."
        ));
    }
    Some(parts.join(" "))
}

/// A process-unique suffix for a scratch directory.
fn uuid_like() -> String {
    static NEXT: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
    format!(
        "{}-{}",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::Relaxed)
    )
}
