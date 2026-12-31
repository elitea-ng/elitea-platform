//! The model stage of ingestion (ADR-0027 P3d): entities, facts and
//! relations a model reads out of a file.
//!
//! The Python pipeline's `_process_file_with_chunks` and
//! `_extract_relations_from_file`, with its prompts and type tables
//! ([`assets`]), its JSON repair ([`json`](mod@json)), its chunking ([`chunk`]), its
//! skip rules ([`skip`]) and its two type normalisers ([`types`]). Where it
//! is deliberately different:
//!
//! * **citations are absolute.** The model numbers a chunk's lines from 1;
//!   the Python pipeline computed each chunk's first line and never applied
//!   it, so every citation past the first chunk was wrong;
//! * **text facts are kept.** The text fact prompt asks for a `title`, the
//!   pipeline kept only facts with a `subject`, so every fact of a
//!   document was dropped; here a fact without a subject takes its title;
//! * **relations are extracted.** The Python relation step took the text
//!   from the file's first entity — always the file node, which carries
//!   none — then tried to re-open the file by its repository-relative path
//!   in the service's working directory, found nothing and returned no
//!   relation for any file. Here it reads the file's text, as intended;
//! * **a model edge records where it was found** (`discovered_in_file`,
//!   `confidence`), so an incremental run removes it with its file.

pub mod chunk;
pub mod skip;
// The JSON repair is shared with the graph extraction crate; re-exported so
// every path in this crate stays the same.
pub use elitea_graph_extract::json;
// The prompts and type tables, the type normalisers and the stage's
// per-file result live in the shared core (ADR-0029 decision 7); re-exported
// so every path in this crate stays the same.
pub use elitea_inventory_core::extract::{ModelExtraction, assets, types};

use crate::graph::Citation;
use crate::ingest::ids::entity_id;
use crate::ingest::parse::{ParsedEntity, PendingRelation};
use elitea_engine_core::errors::{EngineError, ErrorType};
use elitea_engine_core::stream::StopSignal;
use serde_json::{Map, Value, json};
use std::collections::{HashMap, HashSet};
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

/// Whether `error` is the stop line.
fn is_cancel(error: &EngineError) -> bool {
    *error == EngineError::cancelled()
}

/// The start of every error [`halting`] gives.
const HALTED: &str = "Ingestion stopped: ";

/// What a run that ends at a refusal before its commit says it kept.
const NOTHING_SAVED: &str =
    "Nothing from this run was saved: the graph is as the last completed run left it.";

/// What it says when the refusal came after the files were read, and the
/// run committed them first ([`halted_after_commit`]).
const READ_FILES_SAVED: &str = "The files this run read were saved; what the refusal left undone (the files without model relations, the community labels, the embeddings) is done by the next run.";

/// The run-ending error for a model refusal no retry can change (#3925):
/// the LLM budget is exhausted (HTTP 402), or the gateway refused the
/// credential (HTTP 401, or the client certificate) or the access (HTTP
/// 403). Every remaining call would get the same answer, so the run stops
/// at the first one, with a message that says why and what to do; `None`
/// for any other failure, which keeps its retries. An error this already
/// rewrote is returned as it is.
#[must_use]
pub fn halting(error: &EngineError) -> Option<EngineError> {
    use elitea_model_client::{BudgetScope, FinalRefusal};
    if error.message.starts_with(HALTED) {
        return Some(error.clone());
    }
    let (why, then) = match elitea_model_client::final_refusal(error)? {
        FinalRefusal::Budget(BudgetScope::Member) => (
            "your member LLM budget is exhausted",
            "Ask a project admin to raise the budget",
        ),
        FinalRefusal::Budget(BudgetScope::Project) => (
            "the project's LLM budget is exhausted",
            "Raise the project's budget",
        ),
        FinalRefusal::Budget(BudgetScope::Provider) => (
            "the model provider refused the request because of its own quota or billing",
            "Check the quota and billing of the provider account",
        ),
        FinalRefusal::Budget(BudgetScope::Unscoped) => (
            "the LLM budget or the model provider's quota is exhausted",
            "Raise the budget or the provider's quota",
        ),
        FinalRefusal::Credential => (
            "the model credential was refused",
            "Check the model's credential",
        ),
        FinalRefusal::Forbidden => (
            "the gateway refused access to the model",
            "Check that the project's model access policy permits this model and its credential",
        ),
    };
    Some(EngineError {
        message: format!(
            "{HALTED}{why} ({}). {NOTHING_SAVED} {then}, then run the ingestion again.",
            error.message
        ),
        ..error.clone()
    })
}

/// A [`halting`] error that came after every file was read: the run
/// committed what it had first, and its message says so.
#[must_use]
pub fn halted_after_commit(error: &EngineError) -> EngineError {
    EngineError {
        message: error.message.replacen(NOTHING_SAVED, READ_FILES_SAVED, 1),
        ..error.clone()
    }
}

/// Why a model call gave no usable answer after every attempt: a stop or a
/// refusal that ends the run ([`halting`]), a failure a later run may not
/// meet (the chunk is counted, and its file read again by the next run), or
/// one a later run would meet too (an answer that is not JSON, a refused
/// request: the chunk gives nothing, as in Python, and is not read again).
type Unanswered = elitea_graph_extract::ask::Unanswered<EngineError>;

/// A model answer in flight.
pub type Answer = Pin<Box<dyn Future<Output = Result<String, EngineError>> + Send>>;

/// One prompt in, the model's text out. The engine's is the gateway
/// client ([`gateway_model`]); tests pass a closure.
#[derive(Clone)]
pub struct Model(Arc<dyn Fn(String) -> Answer + Send + Sync>);

impl std::fmt::Debug for Model {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Model")
    }
}

impl Model {
    pub fn new(call: impl Fn(String) -> Answer + Send + Sync + 'static) -> Self {
        Self(Arc::new(call))
    }

    pub(crate) async fn ask(&self, prompt: String) -> Result<String, EngineError> {
        (self.0)(prompt).await
    }

    /// This model with at most `limit`'s permits of calls in flight: the
    /// ingestion fans out files × chunks (10 × 5 by default), which a
    /// model server with a few slots only queues, and a queued request
    /// keeps the server busy after a stop. A call waits for a permit (a
    /// stop ends the wait) and holds it until its answer, or until its
    /// future is dropped.
    #[must_use]
    pub fn limited(self, limit: Arc<tokio::sync::Semaphore>, stop: StopSignal) -> Self {
        let inner = self.0;
        Self::new(move |prompt| {
            let (inner, limit, stop) = (Arc::clone(&inner), Arc::clone(&limit), stop.clone());
            Box::pin(async move {
                let _permit = tokio::select! {
                    permit = limit.acquire_owned() => permit.map_err(|_| {
                        EngineError::new(ErrorType::Runtime, "the model call limiter was closed")
                    })?,
                    () = stop.stopped() => return Err(EngineError::cancelled()),
                };
                if stop.is_requested() {
                    return Err(EngineError::cancelled());
                }
                (inner)(prompt).await
            })
        })
    }
}

/// The gateway client as a [`Model`]: the prompt as one user message
/// (`LangChain`'s `ChatPromptTemplate.from_template`), temperature 0 and at
/// most 4096 tokens (the Python `ChatOpenAI`), one blocking completion.
#[must_use]
pub fn gateway_model(client: elitea_model_client::chat::ChatClient, stop: StopSignal) -> Model {
    gateway_model_with_usage(client, stop, Arc::default())
}

/// [`gateway_model`], recording every answer's calls and tokens in `usage`
/// (a run's live progress, #3924).
#[must_use]
pub fn gateway_model_with_usage(
    client: elitea_model_client::chat::ChatClient,
    stop: StopSignal,
    usage: Arc<crate::ingest::progress::UsageMeter>,
) -> Model {
    use elitea_model_client::chat::{ChatMessage, ChatRequest, Sampling};
    let client = Arc::new(client);
    Model::new(move |prompt| {
        let (client, stop, usage) = (Arc::clone(&client), stop.clone(), Arc::clone(&usage));
        Box::pin(async move {
            let mut request = ChatRequest::new(vec![ChatMessage::User(prompt)]);
            request.sampling = Sampling::Deterministic;
            request.max_tokens = Some(4096);
            let response = client.complete(&request, &stop).await?;
            usage.record(response.usage.as_ref());
            Ok(response.content)
        })
    })
}

/// The version of what the model stage makes of a file: the prompts and
/// type tables ([`assets`]), the chunking ([`chunk`]) and the conversion
/// of an answer. An extraction checkpoint (#3907) written under another
/// version is never reused, so bump this whenever any of them changes. Two
/// tests fail until it is: one while the prompts asset differs from
/// [`PROMPTS_SHA256`], one while a fixed sample extraction differs from
/// [`EXTRACTION_SHA256`]. Update the version and the digest together.
pub const PROMPT_VERSION: &str = "3";

/// The SHA-256 of the prompts asset ([`assets::ASSET`]) that
/// [`PROMPT_VERSION`] was set for.
pub const PROMPTS_SHA256: &str = "72cf48ae618ef4d6fe1a3073fa1ed7c04dc037f2ee0871035400a80718189616";

/// The SHA-256 of what a fixed sample (a document and a code file, each of
/// several chunks, with fixed model answers) extracts to under
/// [`PROMPT_VERSION`]: the prompts sent, the stored extraction and the
/// relation prompt. It moves with the chunking and the conversion of an
/// answer, which the prompts asset's digest does not see.
pub const EXTRACTION_SHA256: &str =
    "c8e7da61a97dc83e17c6e72d57734a06e12f536b97c9d6679ffd24d2101c574e";

/// How the extractors retry a failed call (a refusal, a transport error,
/// an answer that is not JSON) and how much runs at once.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Tuning {
    /// Attempts per call (Python's `max_retries`, 3).
    pub attempts: u32,
    /// The entity and fact extractors wait `n × this` after attempt `n`
    /// (10 s); the relation step `2^(n-1) ×` it / 10 (1 s, 2 s).
    pub retry_unit: Duration,
    /// Files extracted at once (`max_parallel_extractions`, 10).
    pub parallel_files: usize,
    /// A file's chunks extracted at once (`max_parallel_chunks`, 5).
    pub parallel_chunks: usize,
}

impl Default for Tuning {
    fn default() -> Self {
        Self {
            attempts: 3,
            retry_unit: Duration::from_secs(10),
            parallel_files: 10,
            parallel_chunks: 5,
        }
    }
}

/// `f"{i+1:4d} | {line}"` over the first `limit` lines (`split('\n')`).
fn numbered(content: &str, limit: usize) -> String {
    content
        .split('\n')
        .take(limit)
        .enumerate()
        .map(|(index, line)| format!("{:4} | {line}", index + 1))
        .collect::<Vec<_>>()
        .join("\n")
}

/// Sort a failed call, as the loop of `elitea_graph_extract` asks.
fn classify(error: EngineError) -> Unanswered {
    if is_cancel(&error) {
        return Unanswered::Ended(error);
    }
    // No retry: every attempt would get the same refusal.
    if let Some(halted) = halting(&error) {
        return Unanswered::Ended(halted);
    }
    if elitea_model_client::transient_failure(&error) {
        Unanswered::Transient(error.message)
    } else {
        Unanswered::Persistent(error.message)
    }
}

/// Ask until a parsable answer of the right form (`check`) or the attempts
/// run out (the loop is `elitea_graph_extract::ask::ask_checked`; this gives
/// it the engine's model, its stop flag and its waits).
async fn ask_json(
    model: &Model,
    prompt: &str,
    tuning: Tuning,
    delay: impl Fn(u32) -> Duration,
    stop: &StopSignal,
    check: impl Fn(Vec<Value>) -> Result<Vec<Value>, String>,
) -> Result<Vec<Value>, Unanswered> {
    let delay = &delay;
    let model = elitea_graph_extract::ask::Model {
        ask: move |prompt: String| async move {
            if stop.is_requested() {
                return Err(EngineError::cancelled());
            }
            model.ask(prompt).await
        },
        classify,
        pause: move |attempt: u32| async move {
            tokio::select! {
                () = tokio::time::sleep(delay(attempt)) => Ok(()),
                () = stop.stopped() => Err(EngineError::cancelled()),
            }
        },
    };
    elitea_graph_extract::ask::ask_checked(&model, prompt, tuning.attempts, check).await
}

/// The items of an answer that have the form of one kind (`is_item`), for
/// [`ask_json`]'s check. An answer that wrapped its list in an object
/// (`{"<key>": [...]}`) is unwrapped when that is unambiguous
/// ([`elitea_graph_extract::ask::unwrap_list`]). An empty list is an honest
/// answer. Items that are not of the form are dropped, logged and added to
/// `dropped` (the run reports the count); an answer without a single item of
/// the form is the wrong form (it is asked again, and counted when it stays
/// wrong). `dropped` counts the answer that was kept, not the attempts.
fn listed(
    answer: Vec<Value>,
    key: &str,
    what: &str,
    is_item: fn(&Value) -> bool,
    dropped: &std::sync::atomic::AtomicUsize,
) -> Result<Vec<Value>, String> {
    let answer = elitea_graph_extract::ask::unwrap_list(answer, &[key], is_item);
    let total = answer.len();
    let items: Vec<Value> = answer.into_iter().filter(is_item).collect();
    if items.is_empty() && total > 0 {
        return Err(format!("none of the {total} items is {what}"));
    }
    if items.len() < total {
        tracing::warn!(
            dropped = total - items.len(),
            kept = items.len(),
            what,
            "items of the model's answer are not of the form asked for and are left out"
        );
        dropped.store(total - items.len(), std::sync::atomic::Ordering::Relaxed);
    }
    Ok(items)
}

/// The text of a string, a number or a boolean; `None` for anything else.
/// An object or a list is not a name: a copy of the schema has
/// `{"type": "string"}` where a name goes.
fn scalar_text(value: Option<&Value>) -> Option<String> {
    match value? {
        Value::String(_) | Value::Number(_) | Value::Bool(_) => text_of(value),
        _ => None,
    }
}

/// The text a model entity is called by: its `name`, else the `name` of its
/// `properties`, else its `id`; `None` when none has text.
fn entity_name(entity: &Map<String, Value>) -> Option<String> {
    [
        entity.get("name"),
        entity.get("properties").and_then(|p| p.get("name")),
        entity.get("id"),
    ]
    .into_iter()
    .find_map(|value| scalar_text(value).filter(|text| !text.trim().is_empty()))
}

fn is_entity(item: &Value) -> bool {
    item.as_object()
        .is_some_and(|entity| entity_name(entity).is_some())
}

fn is_fact(item: &Value) -> bool {
    item.as_object().is_some_and(|fact| {
        scalar_text(fact.get("fact_type")).is_some_and(|text| !text.trim().is_empty())
    })
}

fn is_relation(item: &Value) -> bool {
    item.as_object().is_some_and(|relation| {
        ["source_id", "target_id"]
            .iter()
            .all(|key| scalar_text(relation.get(*key)).is_some_and(|text| !text.trim().is_empty()))
    })
}

fn text_of(value: Option<&Value>) -> Option<String> {
    match value? {
        Value::String(text) => Some(text.clone()),
        Value::Null => None,
        other => Some(other.to_string()),
    }
}

// A model may write `12.0`; a line is whole.
#[allow(clippy::cast_possible_truncation)]
fn line_of(value: Option<&Value>) -> Option<i64> {
    match value? {
        Value::Number(number) => number
            .as_i64()
            .or_else(|| number.as_f64().map(|f| f as i64)),
        Value::String(text) => text.trim().parse().ok(),
        _ => None,
    }
}

/// The entity rules a document's chunks get (#3980), placed before the
/// answer format. The frozen Python prompt asks a document for "all
/// entities": at 1000-character chunks that was about twenty items a
/// chunk, a thousand for an ADR, most of them headings and common terms.
pub const PROSE_ENTITY_RULES: &str = "## Rules for this document:
- Extract at most 10 entities from this excerpt: only the most significant ones \
(named features, requirements, business rules, services, workflows, teams or owners).
- Do NOT extract headings, section titles or the document's own title as entities.
- Do NOT extract generic terms or common words (such as system, data, user, process, \
service, decision, context, option) or one entity per sentence.
- Name a concept the same way each time it appears.

";

/// Where [`PROSE_ENTITY_RULES`] go in the entity prompt.
const ANSWER_FORMAT: &str = "Respond with ONLY a JSON array:";

/// The extensions of prose ([`is_prose`]): text and markup documents, and
/// the formats `elitea-doc-extract` reads out as text (PDF, Office,
/// e-mail).
const PROSE_EXTENSIONS: &[&str] = &[
    ".md",
    ".mdx",
    ".markdown",
    ".rst",
    ".txt",
    ".text",
    ".adoc",
    ".asciidoc",
    ".org",
    ".pdf",
    ".doc",
    ".docx",
    ".odt",
    ".rtf",
    ".ppt",
    ".pptx",
    ".odp",
    ".epub",
    ".eml",
    ".msg",
];

/// Whether `path` is prose (#3980): a document read as running text,
/// which gets document-sized chunks ([`chunk::DOCUMENT_CHUNK_SIZE`]) and
/// the [`PROSE_ENTITY_RULES`]. Code and structured files (JSON, YAML, SQL,
/// HTML, CSV, …) keep code-sized chunks and the frozen prompt: a schema or
/// an API description is not ten entities per excerpt.
#[must_use]
pub fn is_prose(path: &str) -> bool {
    let extension = elitea_engine_core::pystr::suffix(path).to_lowercase();
    PROSE_EXTENSIONS.contains(&extension.as_str())
}

/// The lines of a chunk the prompts number: every line of a prose chunk
/// (its size bounds it; a 4,000-character list of short lines runs past
/// 200 lines), else the Python prompts' `limit`.
fn line_limit(path: &str, limit: usize) -> usize {
    if is_prose(path) { usize::MAX } else { limit }
}

/// The entity prompt for one chunk of `file_path`: the frozen prompt, and
/// for prose ([`is_prose`]) the prose rules.
#[must_use]
pub fn entity_prompt(content: &str, file_path: &str, source_toolkit: &str) -> String {
    let prompt = assets::render(
        &assets::assets().prompts.entity,
        &[
            ("content", &numbered(content, line_limit(file_path, 200))),
            ("file_path", file_path),
            ("source_toolkit", source_toolkit),
            ("schema_section", ""),
        ],
    );
    if !is_prose(file_path) {
        return prompt;
    }
    match prompt.rfind(ANSWER_FORMAT) {
        Some(at) => format!("{}{PROSE_ENTITY_RULES}{}", &prompt[..at], &prompt[at..]),
        None => format!("{prompt}\n\n{PROSE_ENTITY_RULES}"),
    }
}

/// `EntityExtractor.extract` for one chunk: the raw entities, line ranges
/// widened to at least five lines (chunk-relative still).
async fn chunk_entities(
    model: &Model,
    chunk: &chunk::Chunk,
    file_path: &str,
    source_toolkit: &str,
    tuning: Tuning,
    stop: &StopSignal,
) -> Result<(Vec<Map<String, Value>>, usize), Unanswered> {
    let prompt = entity_prompt(&chunk.text, file_path, source_toolkit);
    let total_lines = i64::try_from(chunk.text.split('\n').count()).unwrap_or(i64::MAX);
    let dropped = std::sync::atomic::AtomicUsize::new(0);
    let answer = ask_json(
        model,
        &prompt,
        tuning,
        |n| tuning.retry_unit * n,
        stop,
        |answer| {
            listed(
                answer,
                "entities",
                "an entity with a name",
                is_entity,
                &dropped,
            )
        },
    )
    .await?;
    let kept = answer
        .into_iter()
        .filter_map(|value| match value {
            Value::Object(fields) => Some(fields),
            _ => None,
        })
        .map(|mut entity| {
            entity.insert("source_toolkit".to_owned(), json!(source_toolkit));
            entity.insert("file_path".to_owned(), json!(file_path));
            // The check kept only entities that have a name somewhere.
            if let Some(name) = entity_name(&entity) {
                entity.insert("name".to_owned(), json!(name));
            }
            let start = line_of(entity.get("line_start")).unwrap_or(1);
            let end = line_of(entity.get("line_end")).unwrap_or(start);
            if end - start < 2 {
                let center = (start + end).div_euclid(2);
                entity.insert("line_start".to_owned(), json!((center - 2).max(1)));
                entity.insert("line_end".to_owned(), json!((center + 2).min(total_lines)));
            }
            entity
        })
        .collect();
    Ok((kept, dropped.into_inner()))
}

/// `EntityExtractor._deduplicate_entities`.
fn dedupe_entities(entities: Vec<Map<String, Value>>) -> Vec<Map<String, Value>> {
    let mut kept: Vec<Map<String, Value>> = Vec::new();
    let mut index: HashMap<(String, String), usize> = HashMap::new();
    for entity in entities {
        let kind = text_of(entity.get("type")).unwrap_or_else(|| "unknown".to_owned());
        // `properties.name`, else `id`, as before (so entities that worked
        // keep their key), else the accepted name of `entity_name`: an
        // entity that carries only a top-level `name` is its own entity.
        let name = entity
            .get("properties")
            .and_then(|p| p.get("name"))
            .or_else(|| entity.get("id"))
            .and_then(Value::as_str)
            .map(str::to_owned)
            .or_else(|| entity_name(&entity))
            .unwrap_or_default();
        let normalized =
            elitea_engine_core::pystr::strip(&name.to_lowercase()).replace(['_', '-'], " ");
        let key = (kind, normalized);
        if let Some(&at) = index.get(&key) {
            if let Some(Value::Object(new)) = entity.get("properties") {
                let existing = kept[at]
                    .entry("properties")
                    .or_insert_with(|| Value::Object(Map::new()));
                if let Value::Object(existing) = existing {
                    for (k, v) in new {
                        existing.entry(k.clone()).or_insert_with(|| v.clone());
                    }
                }
            }
        } else {
            index.insert(key, kept.len());
            kept.push(entity);
        }
    }
    kept
}

/// `FactExtractor.extract` / `extract_code` for one chunk.
async fn chunk_facts(
    model: &Model,
    chunk: &chunk::Chunk,
    file_path: &str,
    source_toolkit: &str,
    code: bool,
    tuning: Tuning,
    stop: &StopSignal,
) -> Result<(Vec<Map<String, Value>>, usize), Unanswered> {
    let tables = assets::assets();
    let prompt = if code {
        assets::render(
            &tables.prompts.code_fact,
            &[
                ("content", &numbered(&chunk.text, 200)),
                ("file_path", file_path),
            ],
        )
    } else {
        assets::render(
            &tables.prompts.fact,
            &[
                (
                    "content",
                    &numbered(&chunk.text, line_limit(file_path, 300)),
                ),
                ("file_path", file_path),
                ("source_toolkit", source_toolkit),
            ],
        )
    };
    // A fact chunk that fails gives no fact, as in Python; one that failed
    // for a passing reason is counted, and its file read again (#3925).
    let dropped = std::sync::atomic::AtomicUsize::new(0);
    let answer = ask_json(
        model,
        &prompt,
        tuning,
        |n| tuning.retry_unit * n,
        stop,
        |answer| {
            listed(
                answer,
                "facts",
                "a fact with a fact_type",
                is_fact,
                &dropped,
            )
        },
    )
    .await?;
    let allowed = if code {
        &tables.code_fact_types
    } else {
        &tables.fact_types
    };
    let kept = answer
        .into_iter()
        .filter_map(|value| match value {
            Value::Object(fields) => Some(fields),
            _ => None,
        })
        .filter_map(|mut fact| {
            let fact_type = text_of(fact.get("fact_type"))
                .unwrap_or_default()
                .to_lowercase();
            if !allowed.contains(&fact_type) {
                return None;
            }
            if !fact.contains_key("id") {
                let key = if code { "subject" } else { "title" };
                let seed = format!(
                    "{file_path}:{}:{fact_type}",
                    text_of(fact.get(key)).unwrap_or_default()
                );
                fact.insert("id".to_owned(), json!(&md5_hex(&seed)[..12]));
            }
            fact.insert("source_toolkit".to_owned(), json!(source_toolkit));
            fact.insert("file_path".to_owned(), json!(file_path));
            fact.entry("confidence").or_insert(json!(0.7));
            Some(fact)
        })
        .collect();
    Ok((kept, dropped.into_inner()))
}

fn md5_hex(text: &str) -> String {
    use md5::{Digest, Md5};
    use std::fmt::Write as _;
    let mut hex = String::with_capacity(32);
    for byte in Md5::digest(text.as_bytes()) {
        let _ = write!(hex, "{byte:02x}");
    }
    hex
}

fn confidence(fact: &Map<String, Value>) -> f64 {
    fact.get("confidence")
        .and_then(Value::as_f64)
        .unwrap_or(0.0)
}

/// `FactExtractor._deduplicate_facts` (one chunk list at a time, as
/// `extract_batch` called it over a file's chunks).
fn dedupe_facts(facts: Vec<Map<String, Value>>) -> Vec<Map<String, Value>> {
    let mut kept: Vec<Map<String, Value>> = Vec::new();
    let mut index: HashMap<(String, String), usize> = HashMap::new();
    for mut fact in facts {
        let fact_type = text_of(fact.get("fact_type")).unwrap_or_else(|| "unknown".to_owned());
        let title = text_of(fact.get("title").or_else(|| fact.get("id"))).unwrap_or_default();
        let mut normalized = elitea_engine_core::pystr::strip(&title.to_lowercase()).to_owned();
        for word in ["the", "a", "an", "is", "are", "was", "were"] {
            normalized = normalized.replace(&format!(" {word} "), " ");
        }
        let normalized = elitea_engine_core::pystr::split_whitespace(&normalized)
            .collect::<Vec<_>>()
            .join(" ");
        let key = (fact_type, normalized);
        if let Some(&at) = index.get(&key) {
            let existing = &mut kept[at];
            let (winner, loser) = if confidence(&fact) > confidence(existing) {
                (&mut fact, existing.clone())
            } else {
                (existing, fact.clone())
            };
            if let Some(Value::Object(from)) = loser.get("properties") {
                let into = winner
                    .entry("properties")
                    .or_insert_with(|| Value::Object(Map::new()));
                if let Value::Object(into) = into {
                    for (k, v) in from {
                        into.entry(k.clone()).or_insert_with(|| v.clone());
                    }
                }
            }
            if confidence(&fact) > confidence(&kept[at]) {
                kept[at] = fact;
            }
        } else {
            index.insert(key, kept.len());
            kept.push(fact);
        }
    }
    kept
}

/// The code-like extensions that get the code fact prompt
/// (`_is_code_file or _is_code_like_file`). A code-like file without a
/// parser (`crate::ingest::parse::language_of` is `None`: `.sh`, `.rb`,
/// `.lua`, C, …) is what Python's `run()` gave its file node and the model
/// stage, and nothing else (`tests/code_like.rs`).
#[must_use]
pub fn is_code_like(path: &str) -> bool {
    let extension = elitea_engine_core::pystr::suffix(path).to_lowercase();
    let name = elitea_engine_core::pystr::file_name(path).to_lowercase();
    matches!(name.as_str(), "makefile" | "gnumakefile")
        || matches!(
            extension.as_str(),
            ".py"
                | ".pyx"
                | ".pyi"
                | ".js"
                | ".jsx"
                | ".ts"
                | ".tsx"
                | ".mjs"
                | ".cjs"
                | ".java"
                | ".kt"
                | ".kts"
                | ".cs"
                | ".rs"
                | ".swift"
                | ".go"
                | ".lua"
                | ".pl"
                | ".pm"
                | ".perl"
                | ".rb"
                | ".php"
                | ".sh"
                | ".bash"
                | ".zsh"
                | ".fish"
                | ".ps1"
                | ".bat"
                | ".cmd"
                | ".scala"
                | ".clj"
                | ".cljs"
                | ".ex"
                | ".exs"
                | ".erl"
                | ".hrl"
                | ".hs"
                | ".ml"
                | ".fs"
                | ".fsx"
                | ".r"
                | ".jl"
                | ".dart"
                | ".nim"
                | ".v"
                | ".zig"
                | ".cr"
                | ".d"
                | ".c"
                | ".cpp"
                | ".cc"
                | ".cxx"
                | ".h"
                | ".hpp"
                | ".hh"
                | ".hxx"
                | ".ipp"
                | ".inl"
                | ".tcc"
                | ".m"
                | ".mm"
                | ".groovy"
                | ".gradle"
                | ".cmake"
                | ".makefile"
                | ".mk"
        )
}

/// One file for the model stage.
#[derive(Debug, Clone, Copy)]
pub struct FileInput<'a> {
    /// The cited path.
    pub path: &'a str,
    pub text: &'a str,
    pub content_hash: &'a str,
    pub source_toolkit: &'a str,
    /// The lowercased names the parser found: a model entity of a code
    /// type with one of them is the parser's, and dropped.
    pub parser_names: &'a HashSet<String>,
}

/// One file through the model (`_process_file_with_chunks`, the model
/// half): its chunks' entities and facts, converted, file-deduplicated.
///
/// # Errors
///
/// A stop, or a refusal that ends the run ([`halting`]): the budget is
/// exhausted or the gateway refused the call. A chunk whose entities or
/// facts failed for a passing reason (`transient_failure`) is counted in
/// `failed_chunks`, and the ingestion does not record the file as read
/// (#3925); one that failed for a lasting reason (an answer that is not
/// JSON, a refused request) gives nothing, as in Python, since reading it
/// again would fail the same way.
pub async fn extract_file(
    model: &Model,
    input: &FileInput<'_>,
    tuning: Tuning,
    stop: &StopSignal,
) -> Result<ModelExtraction, EngineError> {
    let FileInput {
        path,
        text,
        source_toolkit,
        ..
    } = *input;
    let chunks = chunk::chunks(path, text);
    let code = is_code_like(path);
    let semaphore = Arc::new(tokio::sync::Semaphore::new(tuning.parallel_chunks.max(1)));
    let entity_calls = chunks.iter().enumerate().map(|(index, chunk)| {
        let semaphore = Arc::clone(&semaphore);
        async move {
            let _permit = semaphore.acquire().await;
            (
                index,
                chunk.start_line,
                chunk_entities(model, chunk, path, source_toolkit, tuning, stop).await,
            )
        }
    });
    let fact_calls = async {
        let mut facts = Vec::new();
        let mut tally = Tally::default();
        for (index, chunk) in chunks.iter().enumerate() {
            let found =
                match chunk_facts(model, chunk, path, source_toolkit, code, tuning, stop).await {
                    Ok((found, dropped)) => {
                        tally.dropped += dropped;
                        found
                    }
                    Err(Unanswered::Ended(error)) => return Err(error),
                    Err(unanswered) => {
                        tally.record(
                            index,
                            unanswered_chunk(path, chunk.start_line, "facts", &unanswered),
                        );
                        continue;
                    }
                };
            for mut fact in found {
                shift_lines(&mut fact, chunk.start_line);
                facts.push(fact);
            }
        }
        Ok::<_, EngineError>((dedupe_facts(facts), tally))
    };
    let (entity_results, facts) =
        tokio::join!(futures_util::future::join_all(entity_calls), fact_calls);
    if stop.is_requested() {
        return Err(EngineError::cancelled());
    }
    let (facts, mut tally) = facts?;
    let mut raw_entities = Vec::new();
    for (index, start_line, result) in entity_results {
        match result {
            Ok((entities, dropped)) => {
                tally.dropped += dropped;
                raw_entities.extend(entities.into_iter().map(|mut entity| {
                    shift_lines(&mut entity, start_line);
                    entity
                }));
            }
            Err(Unanswered::Ended(error)) => return Err(error),
            Err(unanswered) => {
                tally.record(
                    index,
                    unanswered_chunk(path, start_line, "entities", &unanswered),
                );
            }
        }
    }
    // A chunk whose entities or facts failed is one failed chunk.
    // A chunk is counted once: a chunk whose entities failed for a passing
    // reason and whose facts were unusable is a failed chunk (it is read
    // again), not an unreadable one.
    let failed_chunks = tally.failed.len();
    let unreadable_chunks = tally.unreadable.difference(&tally.failed).count();
    let dropped_items = tally.dropped;
    let mut entities = convert_entities(raw_entities, input);
    entities.extend(convert_facts(facts, input));
    Ok(ModelExtraction {
        entities,
        failed_chunks,
        unreadable_chunks,
        dropped_items,
    })
}

/// What became of a chunk the model gave nothing for.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Lost {
    /// A passing reason: the chunk counts as failed, and its file is read
    /// again.
    Failed,
    /// A lasting reason (not JSON, the wrong form, a refused request): the
    /// chunk gives nothing, is counted and reported, and is not read again.
    Unreadable,
    /// A stop or a refusal: the caller passes it on.
    Ended,
}

/// The chunks of one file the model gave nothing for, by index.
#[derive(Debug, Default)]
struct Tally {
    failed: HashSet<usize>,
    unreadable: HashSet<usize>,
    /// Items of usable answers that were not of the form asked for.
    dropped: usize,
}

impl Tally {
    fn record(&mut self, index: usize, lost: Lost) {
        match lost {
            Lost::Failed => self.failed.insert(index),
            Lost::Unreadable => self.unreadable.insert(index),
            Lost::Ended => false,
        };
    }
}

/// Log a chunk the model gave nothing for, and say what becomes of it.
fn unanswered_chunk(path: &str, start_line: usize, what: &str, unanswered: &Unanswered) -> Lost {
    match unanswered {
        Unanswered::Transient(reason) => {
            tracing::warn!(path, start_line, what, %reason, "a model chunk failed after every retry; the next run reads the file again");
            Lost::Failed
        }
        Unanswered::Persistent(reason) => {
            tracing::warn!(path, start_line, what, %reason, "a model chunk gave no usable answer after every retry; it is left out and counted");
            Lost::Unreadable
        }
        Unanswered::Ended(_) => Lost::Ended,
    }
}

/// The citation of a model item in `input`'s file.
fn citation_in(input: &FileInput<'_>, item: &Map<String, Value>) -> Citation {
    Citation {
        file_path: input.path.to_owned(),
        line_start: line_of(item.get("line_start")),
        line_end: line_of(item.get("line_end")),
        source_toolkit: Some(input.source_toolkit.to_owned()),
        doc_id: Some(format!("{}://{}", input.source_toolkit, input.path)),
        content_hash: Some(input.content_hash.to_owned()),
    }
}

/// The model's entities as graph entities: types through the ingestion
/// normaliser, the parser's own names dropped, the file-level
/// deduplication by (type, name) merging properties into the first.
fn convert_entities(
    raw_entities: Vec<Map<String, Value>>,
    input: &FileInput<'_>,
) -> Vec<ParsedEntity> {
    let path = input.path;
    let parser_names = input.parser_names;
    let code_layer = [
        "class",
        "function",
        "method",
        "module",
        "interface",
        "constant",
        "variable",
        "import",
        "property",
        "field",
    ];
    let mut converted = Vec::new();
    for entity in dedupe_entities(raw_entities) {
        // No entity is made up for an item without a name: the answer's
        // form was checked, and a checkpoint of an older run is not trusted.
        let Some(name) = entity_name(&entity) else {
            continue;
        };
        let kind = types::normalize_ingestion(
            &text_of(entity.get("type")).unwrap_or_else(|| "unknown".to_owned()),
        );
        if parser_names.contains(&name.to_lowercase()) && code_layer.contains(&kind.as_str()) {
            continue;
        }
        let properties: Map<String, Value> = entity
            .iter()
            .filter(|(key, _)| {
                !matches!(
                    key.as_str(),
                    "id" | "name" | "type" | "content" | "text" | "line_start" | "line_end"
                )
            })
            .map(|(k, v)| (k.clone(), v.clone()))
            .collect();
        converted.push(ParsedEntity {
            id: entity_id(&kind, &name, Some(path)),
            name,
            entity_type: kind,
            citation: citation_in(input, &entity),
            properties,
        });
    }
    // File-level deduplication by (type, name): properties merge into the
    // first.
    let mut entities: Vec<ParsedEntity> = Vec::new();
    for entity in converted {
        let key = (entity.entity_type.clone(), entity.name.to_lowercase());
        if let Some(existing) = entities
            .iter_mut()
            .find(|e| (e.entity_type.clone(), e.name.to_lowercase()) == key)
        {
            if let Some(Value::Object(new)) = entity.properties.get("properties") {
                let into = existing
                    .properties
                    .entry("properties")
                    .or_insert_with(|| Value::Object(Map::new()));
                if let Value::Object(into) = into {
                    for (k, v) in new {
                        into.entry(k.clone()).or_insert_with(|| v.clone());
                    }
                }
            }
        } else {
            entities.push(entity);
        }
    }
    entities
}

/// The model's facts as graph entities: a subject (or, for a document
/// fact, its title), generic ones dropped, deduplicated by (`fact_type`,
/// subject) with the more confident winning.
fn convert_facts(facts: Vec<Map<String, Value>>, input: &FileInput<'_>) -> Vec<ParsedEntity> {
    let path = input.path;
    // Facts: a subject (or, for a document fact, its title); generic ones
    // dropped; deduplicated by (fact_type, subject), the more confident
    // winning.
    let mut fact_entities: Vec<ParsedEntity> = Vec::new();
    for fact in facts {
        let subject = text_of(fact.get("subject"))
            .filter(|s| !elitea_engine_core::pystr::strip(s).is_empty())
            .or_else(|| text_of(fact.get("title")))
            .map(|s| elitea_engine_core::pystr::strip(&s).to_owned())
            .unwrap_or_default();
        if subject.is_empty()
            || matches!(
                subject.to_lowercase().as_str(),
                "unknown" | "unknown fact" | "n/a" | "none"
            )
        {
            continue;
        }
        let fact_type = text_of(fact.get("fact_type")).unwrap_or_else(|| "unknown".to_owned());
        let prefix: String = subject.chars().take(30).collect();
        let fact_confidence = fact.get("confidence").cloned().unwrap_or(json!(0.8));
        let mut properties = Map::new();
        properties.insert("fact_type".to_owned(), json!(fact_type));
        properties.insert("subject".to_owned(), json!(subject));
        properties.insert(
            "predicate".to_owned(),
            fact.get("predicate").cloned().unwrap_or(Value::Null),
        );
        properties.insert(
            "object".to_owned(),
            fact.get("object").cloned().unwrap_or(Value::Null),
        );
        properties.insert("confidence".to_owned(), fact_confidence.clone());
        if let Some(Value::Object(extra)) = fact.get("properties") {
            for (k, v) in extra {
                properties.entry(k.clone()).or_insert_with(|| v.clone());
            }
        }
        let candidate = ParsedEntity {
            id: entity_id("fact", &format!("{fact_type}_{prefix}"), Some(path)),
            name: subject.clone(),
            entity_type: "fact".to_owned(),
            citation: citation_in(input, &fact),
            properties,
        };
        let key_of = |e: &ParsedEntity| {
            (
                e.properties.get("fact_type").cloned(),
                e.name.to_lowercase(),
            )
        };
        let key = key_of(&candidate);
        if let Some(existing) = fact_entities.iter_mut().find(|e| key_of(e) == key) {
            let better = fact_confidence.as_f64().unwrap_or(0.0)
                > existing
                    .properties
                    .get("confidence")
                    .and_then(Value::as_f64)
                    .unwrap_or(0.0);
            if better {
                *existing = candidate;
            }
        } else {
            fact_entities.push(candidate);
        }
    }
    fact_entities
}

/// Make a chunk-relative citation absolute.
fn shift_lines(item: &mut Map<String, Value>, start_line: usize) {
    let offset = i64::try_from(start_line).unwrap_or(1) - 1;
    for key in ["line_start", "line_end"] {
        if let Some(line) = line_of(item.get(key)) {
            item.insert(key.to_owned(), json!(line + offset));
        }
    }
}

/// `RelationExtractor.build_entity_id_lookup` + `resolve_entity_id`.
pub struct IdResolver {
    lookup: HashMap<String, String>,
    /// `(snake name, id, its words of three characters or more)`: the
    /// words are split once here, not once per entity per reference
    /// resolved (#3980).
    by_name: Vec<(String, String, HashSet<String>)>,
}

fn snake(text: &str) -> String {
    text.to_lowercase().replace([' ', '-', ':'], "_")
}

impl IdResolver {
    /// From `(id, name, type)` of every graph entity, in graph order.
    #[must_use]
    pub fn new<'a>(entities: impl IntoIterator<Item = (&'a str, &'a str, &'a str)>) -> Self {
        let mut lookup = HashMap::new();
        let mut by_name: Vec<(String, String, HashSet<String>)> = Vec::new();
        let mut name_position: HashMap<String, usize> = HashMap::new();
        for (id, name, kind) in entities {
            if id.is_empty() {
                continue;
            }
            lookup.insert(id.to_owned(), id.to_owned());
            lookup.insert(id.to_lowercase(), id.to_owned());
            if !name.is_empty() {
                lookup.insert(name.to_owned(), id.to_owned());
                lookup.insert(name.to_lowercase(), id.to_owned());
                let snake_name = snake(name);
                lookup.insert(snake_name.clone(), id.to_owned());
                let short = snake_name
                    .replace("_a_", "_")
                    .replace("_an_", "_")
                    .replace("_the_", "_")
                    .replace("_your_", "_")
                    .replace("_my_", "_");
                lookup.insert(short, id.to_owned());
                let typed = format!("{kind}:{snake_name}");
                lookup.insert(typed.to_lowercase(), id.to_owned());
                lookup.insert(typed, id.to_owned());
                let words: HashSet<String> = snake_name
                    .split('_')
                    .filter(|w| w.chars().count() >= 3)
                    .map(str::to_owned)
                    .collect();
                // A dict: a later entity of the same snake name replaces
                // the earlier one in place.
                if let Some(&at) = name_position.get(&snake_name) {
                    by_name[at] = (snake_name, id.to_owned(), words);
                } else {
                    name_position.insert(snake_name.clone(), by_name.len());
                    by_name.push((snake_name, id.to_owned(), words));
                }
            }
        }
        Self { lookup, by_name }
    }

    /// The id a model's reference names, if it names one closely enough.
    #[must_use]
    pub fn resolve(&self, reference: &str) -> Option<String> {
        if reference.is_empty() {
            return None;
        }
        if let Some(id) = self.lookup.get(reference) {
            return Some(id.clone());
        }
        let lower = reference.to_lowercase();
        if let Some(id) = self.lookup.get(&lower) {
            return Some(id.clone());
        }
        let reference_snake = lower.replace([' ', '-', ':'], "_");
        if let Some(id) = self.lookup.get(&reference_snake) {
            return Some(id.clone());
        }
        let words: HashSet<&str> = reference_snake
            .split('_')
            .filter(|w| w.chars().count() >= 3)
            .collect();
        if words.is_empty() {
            return None;
        }
        let mut best = None;
        let mut best_score = 0;
        let long_reference = reference_snake.chars().count() >= 10;
        for (name, id, significant) in &self.by_name {
            if long_reference
                && (name.contains(&reference_snake) || reference_snake.contains(name.as_str()))
            {
                return Some(id.clone());
            }
            if significant.is_empty() {
                continue;
            }
            let overlap = words
                .iter()
                .filter(|word| significant.contains(**word))
                .count();
            let min_words = words.len().min(significant.len());
            #[allow(clippy::cast_precision_loss)]
            let enough = overlap as f64 >= min_words as f64 * 0.5;
            if overlap >= 2 && overlap > best_score && enough {
                best_score = overlap;
                best = Some(id.clone());
            }
        }
        best
    }
}

/// `_extract_relations_from_file` + `RelationExtractor.extract` for one
/// file: the model reads the file's first 4000 characters and the first 20
/// of its entities (single-word code names left out), and its relations
/// are resolved against every graph entity and kept at confidence 0.5 or
/// more.
///
/// # Errors
///
/// A stop, or a refusal that ends the run ([`halting`]). `Ok(None)`: the
/// call failed for a passing reason (`transient_failure`), and the file
/// must be read again (#3925); a call that failed for a lasting reason
/// yields no relation, as in Python.
pub async fn extract_relations(
    model: &Model,
    path: &str,
    text: &str,
    file_entities: &[(String, String, String)],
    resolver: &IdResolver,
    tuning: Tuning,
    stop: &StopSignal,
) -> Result<Option<Vec<PendingRelation>>, EngineError> {
    let Some(prompt) = relation_prompt(text, file_entities) else {
        return Ok(Some(Vec::new()));
    };
    Ok(match ask_relations(model, &prompt, tuning, stop).await? {
        RelationAnswer::Answered(answer, _) => Some(resolve_relations(&answer, path, resolver)),
        RelationAnswer::Unread(reason) => {
            tracing::warn!(path, %reason, "the model relation step failed after every retry; the next run reads the file again");
            None
        }
        RelationAnswer::Nothing(reason) => {
            tracing::warn!(path, %reason, "the model gave no usable relations for the file; they are left out and the file is not read again");
            Some(Vec::new())
        }
    })
}

/// The relation prompt of one file ([`extract_relations`]), or `None` when
/// fewer than two of its entities are listed (no call is made).
#[must_use]
pub fn relation_prompt(text: &str, file_entities: &[(String, String, String)]) -> Option<String> {
    let listed: Vec<&(String, String, String)> = file_entities
        .iter()
        .filter(|(_, name, kind)| {
            let code = matches!(
                kind.to_lowercase().as_str(),
                "function" | "variable" | "constant" | "import" | "class" | "method"
            );
            let single = elitea_engine_core::pystr::split_whitespace(name).count() <= 1
                && name.chars().count() <= 15;
            !(code && single)
        })
        .take(20)
        .collect();
    if listed.len() < 2 {
        return None;
    }
    let entities_list = listed
        .iter()
        .map(|(id, name, kind)| format!("- {id} -> {name} ({kind})"))
        .collect::<Vec<_>>()
        .join("\n");
    let content: String = text.chars().take(4000).collect();
    Some(assets::render(
        &assets::assets().prompts.relation,
        &[
            ("content", &content),
            ("entities_list", &entities_list),
            ("schema_section", ""),
        ],
    ))
}

/// What one relation call gave ([`ask_relations`]).
#[derive(Debug)]
pub enum RelationAnswer {
    /// The model's answer.
    /// The relation items, and how many of the answer's items were not of
    /// the form asked for and were left out.
    Answered(Vec<Value>, usize),
    /// Every attempt failed for a passing reason (`transient_failure`):
    /// the file is recorded as incomplete and read again (#3925).
    Unread(String),
    /// Every attempt failed for a lasting reason (an answer that is not
    /// JSON or has the wrong form, a refused request): no relation, as in
    /// Python, and the file is not read again. The run counts it
    /// ([`ModelRelations::unreadable`](crate::ingest::ModelRelations)) and
    /// says so. The reason is the last attempt's.
    Nothing(String),
}

/// The model's answer to a relation prompt.
///
/// # Errors
///
/// A stop, or a refusal that ends the run ([`halting`]).
pub async fn ask_relations(
    model: &Model,
    prompt: &str,
    tuning: Tuning,
    stop: &StopSignal,
) -> Result<RelationAnswer, EngineError> {
    let delay = |n: u32| tuning.retry_unit / 10 * 2u32.saturating_pow(n - 1);
    let dropped = std::sync::atomic::AtomicUsize::new(0);
    let relations = |answer| {
        listed(
            answer,
            "relations",
            "a relation with source_id and target_id",
            is_relation,
            &dropped,
        )
    };
    match ask_json(model, prompt, tuning, delay, stop, relations).await {
        Ok(answer) => Ok(RelationAnswer::Answered(answer, dropped.into_inner())),
        Err(Unanswered::Ended(error)) => Err(error),
        Err(Unanswered::Transient(reason)) => Ok(RelationAnswer::Unread(reason)),
        Err(Unanswered::Persistent(reason)) => Ok(RelationAnswer::Nothing(reason)),
    }
}

/// The relations of a relation answer found in `path`, resolved against
/// `resolver`: both ends known and confidence 0.5 or more.
#[must_use]
pub fn resolve_relations(
    answer: &[Value],
    path: &str,
    resolver: &IdResolver,
) -> Vec<PendingRelation> {
    let mut relations: Vec<PendingRelation> = Vec::new();
    for relation in answer {
        let Value::Object(relation) = relation else {
            continue;
        };
        let source = resolver.resolve(&text_of(relation.get("source_id")).unwrap_or_default());
        let target = resolver.resolve(&text_of(relation.get("target_id")).unwrap_or_default());
        let (Some(source), Some(target)) = (source, target) else {
            continue;
        };
        let confidence = relation
            .get("confidence")
            .and_then(Value::as_f64)
            .unwrap_or(0.0);
        if confidence < 0.5 {
            continue;
        }
        relations.push(PendingRelation {
            source_id: Some(source),
            target_id: Some(target),
            source_symbol: String::new(),
            target_symbol: String::new(),
            relation_type: text_of(relation.get("relation_type"))
                .unwrap_or_else(|| "RELATED_TO".to_owned()),
            discovered_in_file: path.to_owned(),
            confidence,
            is_cross_file: false,
        });
    }
    relations
}

/// The stored form of a file's model extraction (an extraction
/// checkpoint, #3907).
#[must_use]
pub fn extraction_to_value(extraction: &ModelExtraction) -> Value {
    let entities: Vec<Value> = extraction
        .entities
        .iter()
        .map(|entity| {
            json!({
                "id": entity.id,
                "name": entity.name,
                "entity_type": entity.entity_type,
                "citation": entity.citation.to_value(),
                "properties": entity.properties,
            })
        })
        .collect();
    json!({
        "entities": entities,
        "failed_chunks": extraction.failed_chunks,
        "unreadable_chunks": extraction.unreadable_chunks,
        "dropped_items": extraction.dropped_items,
    })
}

/// [`extraction_to_value`] read back; `None` for a value it did not write.
#[must_use]
pub fn extraction_from_value(value: &Value) -> Option<ModelExtraction> {
    let text = |entity: &Value, key: &str| entity.get(key)?.as_str().map(str::to_owned);
    let entities = value
        .get("entities")?
        .as_array()?
        .iter()
        .map(|entity| {
            Some(ParsedEntity {
                id: text(entity, "id")?,
                name: text(entity, "name")?,
                entity_type: text(entity, "entity_type")?,
                citation: Citation::from_value(entity.get("citation")?),
                properties: entity.get("properties")?.as_object()?.clone(),
            })
        })
        .collect::<Option<Vec<_>>>()?;
    let failed_chunks = usize::try_from(value.get("failed_chunks")?.as_u64()?).ok()?;
    // Absent in a checkpoint written before the count existed.
    let unreadable_chunks = value
        .get("unreadable_chunks")
        .and_then(Value::as_u64)
        .and_then(|count| usize::try_from(count).ok())
        .unwrap_or(0);
    let dropped_items = value
        .get("dropped_items")
        .and_then(Value::as_u64)
        .and_then(|count| usize::try_from(count).ok())
        .unwrap_or(0);
    Some(ModelExtraction {
        entities,
        failed_chunks,
        unreadable_chunks,
        dropped_items,
    })
}

#[cfg(test)]
mod tests;
