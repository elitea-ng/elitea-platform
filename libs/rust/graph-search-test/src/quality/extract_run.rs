//! Extraction of every chunk, once, with what it costs.
//!
//! The extraction is `elitea_graph_extract::chunk::extract`: its prompt, its
//! reading of the answer, its repairs. This file only supplies the model as
//! closures: a call goes through the cache of [`super::chat::Chat`], and the
//! tokens, calls and time of every answer are added up. A chunk that gives
//! nothing is recorded with its reason and read again the next time.
//!
//! A first answer is asked at temperature 0; when it is empty or not JSON the
//! chunk is asked again at 0.3 under another cache step, so the retry is a
//! new answer and not the cached one.

use std::sync::Arc;
use std::sync::atomic::{AtomicU32, AtomicU64, Ordering};
use std::time::Instant;

use elitea_graph_extract::ask::as_list;
use elitea_graph_extract::ask::{Model, Unanswered};
use elitea_graph_extract::chunk::{Passage, extract};
use elitea_graph_extract::json::parse_model_json;
use elitea_graph_extract::prompts::PROMPT_VERSION;
use elitea_graph_extract::record::Extraction;
use serde::Serialize;
use serde_json::Value;
use tokio::task::JoinSet;

use super::Res;
use super::chat::{CallError, Chat, Params, Reply};
use super::corpus::ChunkRec;
use super::progress::Progress;
use super::settings::Settings;

/// Added up over every answer of the extraction.
#[derive(Default)]
struct Counters {
    calls: AtomicU64,
    retry_calls: AtomicU64,
    prompt_tokens: AtomicU64,
    completion_tokens: AtomicU64,
    reasoning_tokens: AtomicU64,
    micros: AtomicU64,
    not_strict_json: AtomicU64,
    empty_text: AtomicU64,
    schema_echoes: AtomicU64,
    retried: AtomicU64,
    repaired: AtomicU64,
}

impl Counters {
    fn add(&self, reply: &Reply, attempt: u32) {
        self.calls.fetch_add(1, Ordering::Relaxed);
        if attempt > 1 {
            self.retry_calls.fetch_add(1, Ordering::Relaxed);
        }
        self.prompt_tokens
            .fetch_add(reply.prompt_tokens, Ordering::Relaxed);
        self.completion_tokens
            .fetch_add(reply.completion_tokens, Ordering::Relaxed);
        self.reasoning_tokens
            .fetch_add(reply.reasoning_tokens, Ordering::Relaxed);
        let micros = reply.seconds * 1_000_000.0;
        self.micros.fetch_add(
            format!("{micros:.0}").parse::<u64>().unwrap_or(0),
            Ordering::Relaxed,
        );
        if reply.text.trim().is_empty() {
            self.empty_text.fetch_add(1, Ordering::Relaxed);
        } else if serde_json::from_str::<Value>(reply.text.trim()).is_err() {
            self.not_strict_json.fetch_add(1, Ordering::Relaxed);
        }
    }
}

/// A chunk that gave nothing.
#[derive(Clone, Debug, Serialize)]
pub struct Failure {
    /// The chunk.
    pub chunk: String,
    /// `transient` (a later run may read it) or `persistent`.
    pub kind: String,
    /// Why.
    pub message: String,
}

/// What the extraction cost, for the report.
#[derive(Clone, Debug, Serialize)]
pub struct Report {
    /// The version of the extraction prompts.
    pub prompt_version: String,
    /// The model.
    pub model: String,
    /// The reasoning effort.
    pub effort: String,
    /// Chunks read.
    pub chunks: usize,
    /// Chunks that gave nothing.
    pub failed_chunks: usize,
    /// Of those, a later run may read them.
    pub transient_failures: usize,
    /// Chunks whose extraction holds no entity.
    pub chunks_without_entities: usize,
    /// Answers of the model that the cost adds up (a chunk may take several).
    pub model_calls: u64,
    /// Of those, the answers asked again.
    pub retry_calls: u64,
    /// Answers that were not valid JSON as written (the crate repaired them).
    pub answers_repaired_or_unreadable: u64,
    /// Answers without text.
    pub empty_answers: u64,
    /// Answers in which the model wrote its entities, relations and claims
    /// inside a copy of the schema (`{"type": "object", "properties": {...}}`);
    /// they were read from inside it.
    pub schema_echoes: u64,
    /// First answers that held no records (a copied schema without content,
    /// or not JSON): each was asked again once.
    pub retried_answers: u64,
    /// Of those, the second answer held records and was used.
    pub repaired_answers: u64,
    /// Tokens of the prompts.
    pub prompt_tokens: u64,
    /// Tokens written, reasoning included.
    pub completion_tokens: u64,
    /// Of those, tokens of reasoning.
    pub reasoning_tokens: u64,
    /// The sum of the seconds of every request (the time of the model, not the wall time).
    pub model_seconds: f64,
    /// Seconds this run took (little when the cache answered).
    pub wall_seconds: f64,
    /// Entities, relations and claims written down.
    pub entities: usize,
    /// Relations written down.
    pub relations: usize,
    /// Claims written down.
    pub claims: usize,
    /// Cost per 1,000 chunks.
    pub per_1000_chunks: PerThousand,
}

/// The cost of 1,000 chunks.
#[derive(Clone, Debug, Serialize)]
pub struct PerThousand {
    /// Model calls.
    pub model_calls: f64,
    /// Tokens of the prompts.
    pub prompt_tokens: f64,
    /// Tokens written.
    pub completion_tokens: f64,
    /// Hours of the model's time, one request at a time.
    pub model_hours_serial: f64,
}

enum Outcome {
    Read(Extraction),
    Failed(Failure),
}

/// Reads every chunk. The result has one extraction for each chunk, in order
/// (empty for a chunk that failed).
///
/// # Errors
/// A message when a task cannot be joined.
pub async fn extract_all(
    chat: &Chat,
    settings: &Settings,
    chunks: &[ChunkRec],
    progress: &Arc<Progress>,
) -> Res<(Vec<Extraction>, Vec<Failure>, Report)> {
    let started = Instant::now();
    let counters = Arc::new(Counters::default());
    let settings = Arc::new(settings.clone());
    progress.phase("extract", u64::try_from(chunks.len()).unwrap_or(0));
    let mut results: Vec<Option<Outcome>> = (0..chunks.len()).map(|_| None).collect();
    let mut jobs: JoinSet<(usize, Outcome)> = JoinSet::new();
    let limit = settings.chat_parallel * 2;
    for (index, chunk) in chunks.iter().enumerate() {
        if jobs.len() >= limit {
            collect_one(&mut jobs, &mut results, progress, &counters).await?;
        }
        let (chat, settings, counters, chunk) = (
            chat.clone(),
            Arc::clone(&settings),
            Arc::clone(&counters),
            chunk.clone(),
        );
        jobs.spawn(async move { (index, read_chunk(chat, settings, counters, chunk).await) });
    }
    while !jobs.is_empty() {
        collect_one(&mut jobs, &mut results, progress, &counters).await?;
    }
    progress.flush();
    let mut extractions = Vec::with_capacity(chunks.len());
    let mut failures = Vec::new();
    for outcome in results {
        match outcome {
            Some(Outcome::Read(extraction)) => extractions.push(extraction),
            Some(Outcome::Failed(failure)) => {
                failures.push(failure);
                extractions.push(Extraction::default());
            }
            None => return Err("a chunk was never read".to_owned()),
        }
    }
    let report = report(
        chat,
        &settings,
        &counters,
        &extractions,
        &failures,
        started.elapsed().as_secs_f64(),
    );
    Ok((extractions, failures, report))
}

async fn collect_one(
    jobs: &mut JoinSet<(usize, Outcome)>,
    results: &mut [Option<Outcome>],
    progress: &Arc<Progress>,
    counters: &Counters,
) -> Res<()> {
    if let Some(done) = jobs.join_next().await {
        let (index, outcome) = done.map_err(|e| e.to_string())?;
        let ok = matches!(outcome, Outcome::Read(_));
        if let Some(slot) = results.get_mut(index) {
            *slot = Some(outcome);
        }
        progress.tick(ok, 0, 0);
        progress.note(&format!(
            "completion tokens so far {}",
            counters.completion_tokens.load(Ordering::Relaxed)
        ));
    }
    Ok(())
}

/// The model sometimes answers with a copy of the schema it was shown, its
/// entities, relations and claims inside `properties`:
/// `{"type": "object", "required": [...], "properties": {"entities": [...]}}`.
/// The extractor reads the top level only, so such a chunk would read as
/// having no entity (about one in five chunks with this model). This gives
/// what is inside `properties`, and nothing for any other answer.
fn unwrap_schema_echo(text: &str) -> Option<String> {
    let (start, end) = (text.find('{')?, text.rfind('}')?);
    if end < start {
        return None;
    }
    let value: Value = serde_json::from_str(&text[start..=end]).ok()?;
    if value.get("entities").is_some() {
        return None;
    }
    let inner = value.get("properties")?;
    inner.get("entities")?.as_array()?;
    Some(inner.to_string())
}

/// The extractor finds a fenced block by the first three backticks in the
/// text, even inside a JSON string: an answer that says `"a fenced block
/// marked from ``` to ```"` in a description is cut there and read as not
/// JSON. An answer that is JSON as a whole is therefore passed on as the same
/// JSON with every backtick written `\u0060`, which a reader decodes to the
/// same text. Any other text (a fenced answer, prose around the JSON) is
/// passed on as it is.
fn protect_backticks(text: &str) -> String {
    match serde_json::from_str::<Value>(text.trim()) {
        Ok(value) if text.contains('`') => value.to_string().replace('`', "\\u0060"),
        _ => text.to_owned(),
    }
}

/// The text of an answer that holds records: a JSON object with `entities`,
/// `relations` or `claims` at its top level (an honest `"entities": []`
/// counts), after an answer written inside a copy of the schema has been
/// read from inside it. None for an answer that is not JSON, or JSON
/// without any of the three (the schema copied with no content).
fn usable(text: &str) -> Option<String> {
    let text = protect_backticks(&unwrap_schema_echo(text).unwrap_or_else(|| text.to_owned()));
    let value = parse_model_json(&text)?;
    as_list(value)
        .iter()
        .filter_map(Value::as_object)
        .any(|object| {
            ["entities", "relations", "claims"]
                .iter()
                .any(|key| object.contains_key(*key))
        })
        .then_some(text)
}

/// The first answer of a chunk, made usable. When it holds no records (a
/// copied schema without content, or not JSON) the chunk is asked again
/// once, at temperature 0.3 under its own cache step, and the second answer
/// is used if it holds records. The same for every chunk of every scope; an
/// honest empty answer is final. Both answers stay in the cache.
async fn settle(
    chat: &Chat,
    prompt: &str,
    params: &Params,
    counters: &Counters,
    first: Reply,
) -> String {
    if let Some(text) = usable(&first.text) {
        if unwrap_schema_echo(&first.text).is_some() {
            counters.schema_echoes.fetch_add(1, Ordering::Relaxed);
        }
        return text;
    }
    counters.retried.fetch_add(1, Ordering::Relaxed);
    let again = Params {
        temperature: 0.3,
        ..params.clone()
    };
    if let Ok(second) = chat.complete("extract-fix", prompt, &again).await {
        counters.add(&second, 2);
        if let Some(text) = usable(&second.text) {
            counters.repaired.fetch_add(1, Ordering::Relaxed);
            if unwrap_schema_echo(&second.text).is_some() {
                counters.schema_echoes.fetch_add(1, Ordering::Relaxed);
            }
            return text;
        }
    }
    protect_backticks(&first.text)
}

async fn read_chunk(
    chat: Chat,
    settings: Arc<Settings>,
    counters: Arc<Counters>,
    chunk: ChunkRec,
) -> Outcome {
    let attempt = Arc::new(AtomicU32::new(0));
    let base = Params {
        effort: settings.extract_effort.clone(),
        max_tokens: settings.extract_max_tokens,
        temperature: 0.0,
        seed: None,
    };
    let ask = {
        let (chat, counters, attempt, base) = (
            chat.clone(),
            Arc::clone(&counters),
            Arc::clone(&attempt),
            base,
        );
        move |prompt: String| {
            let (chat, counters, attempt, base) = (
                chat.clone(),
                Arc::clone(&counters),
                Arc::clone(&attempt),
                base.clone(),
            );
            async move {
                let n = attempt.fetch_add(1, Ordering::Relaxed) + 1;
                let (step, params) = if n == 1 {
                    ("extract".to_owned(), base)
                } else {
                    (
                        format!("extract-r{n}"),
                        Params {
                            temperature: 0.3,
                            ..base
                        },
                    )
                };
                let reply = chat.complete(&step, &prompt, &params).await?;
                counters.add(&reply, n);
                if reply.text.trim().is_empty() {
                    return Err(CallError::Persistent(format!(
                        "the model wrote no text (finish: {})",
                        reply.finish
                    )));
                }
                if n == 1 {
                    return Ok(settle(&chat, &prompt, &params, &counters, reply).await);
                }
                match unwrap_schema_echo(&reply.text) {
                    Some(inner) => {
                        counters.schema_echoes.fetch_add(1, Ordering::Relaxed);
                        Ok(protect_backticks(&inner))
                    }
                    None => Ok(protect_backticks(&reply.text)),
                }
            }
        }
    };
    let model = Model {
        ask,
        classify: |error: CallError| match error {
            CallError::Transient(message) => Unanswered::Transient(message),
            CallError::Persistent(message) => Unanswered::Persistent(message),
        },
        pause: |_attempt: u32| async { Ok::<(), CallError>(()) },
    };
    let passage = Passage {
        document: &chunk.document,
        chunk: &chunk.id,
        title: &chunk.title,
        text: &chunk.text,
    };
    match extract(&model, &passage, &[], settings.extract_attempts).await {
        Ok(extraction) => Outcome::Read(extraction),
        Err(unanswered) => {
            let (kind, message) = match unanswered {
                Unanswered::Transient(m) => ("transient", m),
                Unanswered::Persistent(m) => ("persistent", m),
                Unanswered::Ended(error) => ("persistent", format!("{error:?}")),
            };
            Outcome::Failed(Failure {
                chunk: chunk.id.clone(),
                kind: kind.to_owned(),
                message,
            })
        }
    }
}

fn report(
    chat: &Chat,
    settings: &Settings,
    counters: &Counters,
    extractions: &[Extraction],
    failures: &[Failure],
    wall_seconds: f64,
) -> Report {
    let get = |c: &AtomicU64| c.load(Ordering::Relaxed);
    let chunks = extractions.len();
    let per = |value: f64| {
        if chunks == 0 {
            0.0
        } else {
            value / f64::from(u32::try_from(chunks).unwrap_or(u32::MAX)) * 1000.0
        }
    };
    let as_f64 = |n: u64| f64::from(u32::try_from(n).unwrap_or(u32::MAX));
    let model_seconds = as_f64(get(&counters.micros) / 1000) / 1000.0;
    Report {
        prompt_version: PROMPT_VERSION.to_owned(),
        model: chat.model().to_owned(),
        effort: settings.extract_effort.clone(),
        chunks,
        failed_chunks: failures.len(),
        transient_failures: failures.iter().filter(|f| f.kind == "transient").count(),
        chunks_without_entities: extractions.iter().filter(|e| e.entities.is_empty()).count(),
        model_calls: get(&counters.calls),
        retry_calls: get(&counters.retry_calls),
        answers_repaired_or_unreadable: get(&counters.not_strict_json),
        empty_answers: get(&counters.empty_text),
        schema_echoes: get(&counters.schema_echoes),
        retried_answers: get(&counters.retried),
        repaired_answers: get(&counters.repaired),
        prompt_tokens: get(&counters.prompt_tokens),
        completion_tokens: get(&counters.completion_tokens),
        reasoning_tokens: get(&counters.reasoning_tokens),
        model_seconds,
        wall_seconds,
        entities: extractions.iter().map(|e| e.entities.len()).sum(),
        relations: extractions.iter().map(|e| e.relations.len()).sum(),
        claims: extractions.iter().map(|e| e.claims.len()).sum(),
        per_1000_chunks: PerThousand {
            model_calls: per(as_f64(get(&counters.calls))),
            prompt_tokens: per(as_f64(get(&counters.prompt_tokens))),
            completion_tokens: per(as_f64(get(&counters.completion_tokens))),
            model_hours_serial: per(model_seconds) / 3600.0,
        },
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn reply(text: &str, seconds: f64) -> Reply {
        Reply {
            text: text.to_owned(),
            finish: "stop".to_owned(),
            prompt_tokens: 100,
            completion_tokens: 50,
            reasoning_tokens: 10,
            seconds,
            http_attempts: 1,
        }
    }

    #[test]
    fn the_counters_add_up_tokens_calls_and_unreadable_answers() {
        let counters = Counters::default();
        counters.add(&reply("{\"entities\": []}", 2.0), 1);
        counters.add(&reply("```json\n{}\n```", 1.5), 2);
        counters.add(&reply("", 0.5), 3);
        let get = |c: &AtomicU64| c.load(Ordering::Relaxed);
        assert_eq!(get(&counters.calls), 3);
        assert_eq!(get(&counters.retry_calls), 2);
        assert_eq!(get(&counters.prompt_tokens), 300);
        assert_eq!(get(&counters.completion_tokens), 150);
        assert_eq!(get(&counters.reasoning_tokens), 30);
        assert_eq!(get(&counters.not_strict_json), 1);
        assert_eq!(get(&counters.empty_text), 1);
        assert_eq!(get(&counters.micros), 4_000_000);
    }

    #[test]
    fn an_answer_inside_a_copy_of_the_schema_is_read_from_inside() {
        let echo = r#"```json
{"type": "object", "required": ["entities"], "properties": {"entities": [{"name": "A"}], "relations": [], "claims": []}}
```"#;
        let inner = unwrap_schema_echo(echo).expect("unwrapped");
        let value: Value = serde_json::from_str(&inner).expect("json");
        assert_eq!(value["entities"][0]["name"], "A");
        assert!(unwrap_schema_echo(r#"{"entities": [], "relations": []}"#).is_none());
        assert!(unwrap_schema_echo(r#"{"properties": {"other": 1}}"#).is_none());
        assert!(unwrap_schema_echo("no json").is_none());
    }

    #[test]
    fn a_normal_answer_is_never_read_differently() {
        // Every shape of an answer that is not a copy of the schema is left alone.
        let normal = [
            r#"{"entities": [{"name": "A", "type": "x", "description": "d"}], "relations": [], "claims": []}"#,
            r#"{"entities": [], "relations": [], "claims": []}"#,
            "```json\n{\"entities\": [{\"name\": \"properties\"}], \"relations\": [], \"claims\": []}\n```",
            // a top-level `entities` wins even when a `properties` key is also there
            r#"{"entities": [{"name": "A"}], "properties": {"entities": [{"name": "B"}]}}"#,
            // an entity that is itself called "properties"
            r#"{"entities": [{"name": "properties", "description": "{\"entities\": []}"}], "relations": []}"#,
            // the schema copied as it is, with no content: nothing to read from inside
            r#"{"type": "object", "properties": {"entities": {"type": "array"}, "relations": {"type": "array"}}}"#,
            r#"{"properties": {"other": [1]}}"#,
            "[]",
            "not json",
            "",
        ];
        for text in normal {
            assert!(unwrap_schema_echo(text).is_none(), "{text}");
        }
    }

    #[test]
    fn an_answer_is_usable_when_it_holds_records_even_an_empty_list() {
        assert!(usable(r#"{"entities": [], "relations": [], "claims": []}"#).is_some());
        assert!(usable(r#"{"entities": [{"name": "A"}]}"#).is_some());
        assert!(usable(r#"{"relations": []}"#).is_some());
        let echo =
            r#"{"type": "object", "properties": {"entities": [{"name": "A"}], "relations": []}}"#;
        assert!(
            usable(echo)
                .expect("read from inside")
                .contains("\"entities\"")
        );
        // the schema copied with no content, and answers that are not JSON
        assert!(
            usable(r#"{"type": "object", "properties": {"entities": {"type": "array"}}}"#)
                .is_none()
        );
        assert!(usable("I cannot do that.").is_none());
        assert!(usable("{}").is_none());
    }

    #[test]
    fn backticks_inside_a_json_string_do_not_cut_the_answer() {
        let answer = "{\"entities\": [{\"name\": \"fence\", \"description\": \"marked from ``` to ```\"}], \"relations\": [], \"claims\": []}";
        // as the extractor reads it, unprotected: the fence detector cuts it
        assert!(parse_model_json(answer).is_none());
        let safe = protect_backticks(answer);
        assert!(!safe.contains('`'));
        let value = parse_model_json(&safe).expect("readable");
        assert_eq!(
            value["entities"][0]["description"],
            "marked from ``` to ```"
        );
        assert!(usable(answer).is_some());
        // other text is passed on as it is
        let fenced = "```json\n{\"entities\": []}\n```";
        assert_eq!(protect_backticks(fenced), fenced);
        assert_eq!(protect_backticks("no json `x`"), "no json `x`");
        let plain = r#"{"entities": []}"#;
        assert_eq!(protect_backticks(plain), plain);
    }
}
