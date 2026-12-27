//! The questions through the six variants: search, answer, verdict.
//!
//! Phases, each resumable because every model answer is cached:
//!
//! 1. the split of each question into parts (variant B);
//! 2. the embedding of the questions and the parts;
//! 3. the five searches of each question, on the same Qdrant, one reader;
//! 4. the answers of A to E, one prompt for every variant, the same passage
//!    budget, and the answers of F, a model that searches (today's search, at
//!    most `agent_searches` times) under the same total passage budget;
//! 5. the verdicts, one answer at a time, in a seeded random order, the judge
//!    knowing the question, the reference answer and the needed facts but not
//!    the variant.
//!
//! One row is written for each question and variant. Nothing is computed from
//! the rows here; `tools/graph-search-test/quality/report.mjs` does that.

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::future::Future;
use std::pin::Pin;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, Mutex};

use elitea_graph_extract::ask::{Model, Unanswered, ask_json};
use serde::Serialize;
use serde_json::Value;
use tokio::task::JoinSet;

use super::Res;
use super::answer::{
    Context, Passages, Step, agent_prompt, answer_prompt, check_supports, context, judge_prompt,
    read_parts, read_step_text, read_verdict, split_prompt,
};
use super::chat::{CallError, Chat, Params, Reply};
use super::embed::{Embedder, Role, query_text};
use super::progress::Progress;
use super::questions::Question;
use super::rng::shuffle;
use super::settings::Settings;
use crate::filter::Reader;
use crate::layout::TestCollection;
use crate::model::Scope;
use crate::search::{Config, Outcome, Question as SearchQuestion, Searcher, Timings, Variant};
use crate::store::Store;

type Job<T> = Pin<Box<dyn Future<Output = T> + Send + 'static>>;
/// A JSON answer (or why there is none) and what it cost.
type Verdicts = (Result<Vec<Value>, String>, Usage);

/// Calls, tokens and time of some model answers.
#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize)]
pub struct Usage {
    /// Answers.
    pub calls: u64,
    /// Tokens of the prompts.
    pub prompt_tokens: u64,
    /// Tokens written, reasoning included.
    pub completion_tokens: u64,
    /// Of those, reasoning.
    pub reasoning_tokens: u64,
    /// Seconds the requests took.
    pub seconds: f64,
}

impl Usage {
    fn add(&mut self, reply: &Reply) {
        self.calls += 1;
        self.prompt_tokens += reply.prompt_tokens;
        self.completion_tokens += reply.completion_tokens;
        self.reasoning_tokens += reply.reasoning_tokens;
        self.seconds += reply.seconds;
    }

    fn plus(&mut self, other: &Self) {
        self.calls += other.calls;
        self.prompt_tokens += other.prompt_tokens;
        self.completion_tokens += other.completion_tokens;
        self.reasoning_tokens += other.reasoning_tokens;
        self.seconds += other.seconds;
    }
}

/// What a run needs.
pub struct Deps {
    /// The chat model.
    pub chat: Chat,
    /// The embedding model.
    pub embedder: Embedder,
    /// Qdrant.
    pub store: Store,
    /// The test collection.
    pub collection: TestCollection,
    /// The settings.
    pub settings: Settings,
    /// The scope of each namespace.
    pub scopes: HashMap<String, Scope>,
    /// The title of each document.
    pub titles: HashMap<String, String>,
    /// The texts of the chunks of each document, to find the chunk that holds
    /// a supporting quote.
    pub corpus: HashMap<String, Vec<String>>,
    /// The progress file.
    pub progress: Arc<Progress>,
}

/// One row of the results.
#[derive(Clone, Debug, Serialize)]
pub struct Row {
    /// The question.
    pub id: String,
    /// `multi` or `simple`.
    pub kind: String,
    /// `platform-docs` or `benchmark`.
    pub source: String,
    /// `tune` or `final`.
    pub split: String,
    /// `A` to `F`.
    pub variant: String,
    /// The supporting documents.
    pub supporting: Vec<String>,
    /// The documents of the chunks the search returned.
    pub returned_docs: Vec<String>,
    /// The documents of the chunks the answer prompt held.
    pub context_docs: Vec<String>,
    /// Share of the supporting documents among the returned chunks.
    pub recall_returned: f64,
    /// Share of the supporting documents among the chunks of the prompt.
    pub recall_context: f64,
    /// Supporting quotes some chunk of their document holds: only those can
    /// be judged at the level of the chunk.
    pub supports_judgeable: usize,
    /// Of those, the ones a chunk of the prompt holds.
    pub supports_in_context: usize,
    /// Of those, the ones a returned chunk holds.
    pub supports_in_returned: usize,
    /// For each of them, the rank among the returned chunks of the first
    /// chunk that holds it.
    pub support_ranks: Vec<Option<usize>>,
    /// Share of the judgeable supports a chunk of the prompt holds; none
    /// when none can be judged.
    pub chunk_recall_context: Option<f64>,
    /// Share of the judgeable supports a returned chunk holds.
    pub chunk_recall_returned: Option<f64>,
    /// Chunks the search returned.
    pub returned_chunks: usize,
    /// Chunks in the prompt.
    pub context_chunks: usize,
    /// The point ids of the chunks of the prompt, in order.
    pub context_ids: Vec<String>,
    /// Searches the model made (F), else 0.
    pub searches: usize,
    /// What the model searched for (F).
    pub queries: Vec<String>,
    /// Tokens of the passages of the prompt.
    pub context_tokens: usize,
    /// Facts the search returned (graph variants).
    pub facts: usize,
    /// Parts the question was split into (variant B).
    pub parts: usize,
    /// Microseconds the search took, no model call inside.
    pub search_us: u64,
    /// Microseconds of each phase.
    pub phases_us: BTreeMap<String, u64>,
    /// The answer.
    pub answer: String,
    /// Why the answer stopped.
    pub answer_finish: String,
    /// `correct`, `partly`, `wrong`, `judge_failed` or `not_judged`.
    pub verdict: String,
    /// The judge's reason.
    pub reason: String,
    /// Model calls for this answer: the answer (F: every turn), the verdict and, for B, the split.
    pub calls: u64,
    /// Tokens of the prompts of those calls.
    pub prompt_tokens: u64,
    /// Tokens written by those calls.
    pub completion_tokens: u64,
    /// Of those, reasoning.
    pub reasoning_tokens: u64,
    /// Seconds those requests took.
    pub model_seconds: f64,
}

/// What the run did, as `run.json`.
#[derive(Clone, Debug, Serialize)]
pub struct Summary {
    /// Questions run.
    pub questions: usize,
    /// Questions left out because a supporting document is not in the corpus.
    pub left_out: Vec<String>,
    /// Rows written.
    pub rows: usize,
    /// Answers without text.
    pub empty_answers: usize,
    /// Verdicts the judge did not give.
    pub judge_failed: usize,
    /// Splits the model did not give (the question itself was used).
    pub split_failed: usize,
}

/// Runs jobs, at most `limit` at a time, and returns their results in order.
async fn bounded<T: Send + 'static>(
    jobs: Vec<Job<T>>,
    limit: usize,
    mut done: impl FnMut(&T),
) -> Res<Vec<T>> {
    let mut results: Vec<Option<T>> = (0..jobs.len()).map(|_| None).collect();
    let mut set: JoinSet<(usize, T)> = JoinSet::new();
    for (index, job) in jobs.into_iter().enumerate() {
        if set.len() >= limit.max(1)
            && let Some(finished) = set.join_next().await
        {
            let (i, value) = finished.map_err(|e| e.to_string())?;
            done(&value);
            results[i] = Some(value);
        }
        set.spawn(async move { (index, job.await) });
    }
    while let Some(finished) = set.join_next().await {
        let (i, value) = finished.map_err(|e| e.to_string())?;
        done(&value);
        results[i] = Some(value);
    }
    results
        .into_iter()
        .map(|r| r.ok_or_else(|| "a job gave no result".to_owned()))
        .collect()
}

/// A model call whose answer must be JSON: asked again, at a higher
/// temperature and under another cache step, until it parses.
async fn json_call(
    chat: Chat,
    step: &'static str,
    prompt: String,
    base: Params,
    attempts: u32,
) -> (Result<Vec<Value>, String>, Usage) {
    let usage = Arc::new(Mutex::new(Usage::default()));
    let attempt = Arc::new(AtomicU32::new(0));
    let ask = {
        let (chat, usage, attempt) = (chat, Arc::clone(&usage), attempt);
        move |text: String| {
            let (chat, usage, attempt, base) = (
                chat.clone(),
                Arc::clone(&usage),
                Arc::clone(&attempt),
                base.clone(),
            );
            async move {
                let n = attempt.fetch_add(1, Ordering::Relaxed) + 1;
                let (name, params) = if n == 1 {
                    (step.to_owned(), base)
                } else {
                    (
                        format!("{step}-r{n}"),
                        Params {
                            temperature: 0.3,
                            ..base
                        },
                    )
                };
                let reply = chat.complete(&name, &text, &params).await?;
                if let Ok(mut total) = usage.lock() {
                    total.add(&reply);
                }
                if reply.text.trim().is_empty() {
                    return Err(CallError::Persistent(format!(
                        "no text (finish: {})",
                        reply.finish
                    )));
                }
                Ok(reply.text)
            }
        }
    };
    let model = Model {
        ask,
        classify: |error: CallError| match error {
            CallError::Transient(m) => Unanswered::Transient(m),
            CallError::Persistent(m) => Unanswered::Persistent(m),
        },
        pause: |_attempt: u32| async { Ok::<(), CallError>(()) },
    };
    let outcome = ask_json(&model, &prompt, attempts).await;
    let used = usage.lock().map(|u| *u).unwrap_or_default();
    match outcome {
        Ok(values) => (Ok(values), used),
        Err(Unanswered::Transient(m) | Unanswered::Persistent(m)) => (Err(m), used),
        Err(Unanswered::Ended(error)) => (Err(format!("{error:?}")), used),
    }
}

/// What the agent of variant F did for one question.
struct Agent {
    answer: String,
    finish: String,
    queries: Vec<String>,
    usage: Usage,
}

struct Searched {
    variant: &'static str,
    outcome: Outcome,
    context: Context,
    parts: usize,
    agent: Option<Agent>,
}

fn micros(outcome: &Outcome, phase: &str) -> u64 {
    outcome
        .timings
        .0
        .iter()
        .find(|(name, _)| *name == phase)
        .map_or(0, |(_, d)| u64::try_from(d.as_micros()).unwrap_or(u64::MAX))
}

fn recall(wanted: &BTreeSet<String>, got: &[String]) -> f64 {
    if wanted.is_empty() {
        return 0.0;
    }
    let hit = wanted.iter().filter(|d| got.contains(d)).count();
    f64::from(u32::try_from(hit).unwrap_or(u32::MAX))
        / f64::from(u32::try_from(wanted.len()).unwrap_or(u32::MAX))
}

fn unique(documents: impl Iterator<Item = String>) -> Vec<String> {
    let mut seen = BTreeSet::new();
    documents.filter(|d| seen.insert(d.clone())).collect()
}

type Split = (Vec<Vec<String>>, Vec<Usage>, usize);

async fn split_all(deps: &Deps, questions: &[Question]) -> Res<Split> {
    let settings = &deps.settings;
    deps.progress
        .phase("split", u64::try_from(questions.len()).unwrap_or(0));
    let params = Params {
        effort: settings.answer_effort.clone(),
        max_tokens: settings.answer_max_tokens,
        temperature: 0.0,
        seed: None,
    };
    let jobs: Vec<Job<Verdicts>> = questions
        .iter()
        .map(|q| {
            Box::pin(json_call(
                deps.chat.clone(),
                "split",
                split_prompt(&q.question, settings.split_max_parts),
                params.clone(),
                settings.json_attempts,
            )) as Job<_>
        })
        .collect();
    let splits = bounded(jobs, settings.chat_parallel * 2, |(_, u)| {
        deps.progress
            .tick(true, u.prompt_tokens, u.completion_tokens);
    })
    .await?;
    let mut failed = 0;
    let mut parts_of = Vec::new();
    let mut usages = Vec::new();
    for (q, (result, usage)) in questions.iter().zip(splits) {
        let values = result.unwrap_or_default();
        let (parts, ok) = read_parts(&values, &q.question, settings.split_max_parts);
        if !ok {
            failed += 1;
        }
        parts_of.push(parts);
        usages.push(usage);
    }
    Ok((parts_of, usages, failed))
}

async fn embed_questions(
    deps: &Deps,
    questions: &[Question],
    parts_of: &[Vec<String>],
) -> Res<Vec<Vec<f32>>> {
    deps.progress.phase("embed-questions", 1);
    let mut texts: Vec<String> = Vec::new();
    for (q, parts) in questions.iter().zip(parts_of) {
        texts.push(query_text(&deps.settings, &q.question));
        texts.extend(parts.iter().map(|p| query_text(&deps.settings, p)));
    }
    let vectors = deps.embedder.embed(Role::Query, &texts).await?;
    deps.progress.tick(true, 0, 0);
    Ok(vectors)
}

fn search_config(settings: &Settings) -> Config {
    Config {
        top_chunks: settings.top_chunks,
        top_facts: settings.top_facts,
        seed_limit: settings.seed_limit,
        facts_per_hop: settings.facts_per_hop,
        chunk_candidates: settings.chunk_candidates,
        merge_hops: settings.merge_hops,
    }
}

async fn search_all(
    deps: &Deps,
    questions: &[Question],
    parts_of: &[Vec<String>],
    vectors: &[Vec<f32>],
) -> Res<Vec<Vec<Searched>>> {
    let settings = &deps.settings;
    deps.progress
        .phase("search", u64::try_from(questions.len() * 5).unwrap_or(0));
    let config = search_config(settings);
    let reader = Reader::outsider();
    let mut found = Vec::new();
    let mut cursor = 0;
    for (q, parts) in questions.iter().zip(parts_of) {
        let question = SearchQuestion {
            text: q.question.clone(),
            vector: vectors[cursor].clone(),
        };
        let part_questions: Vec<SearchQuestion> = parts
            .iter()
            .enumerate()
            .map(|(i, p)| SearchQuestion {
                text: p.clone(),
                vector: vectors[cursor + 1 + i].clone(),
            })
            .collect();
        cursor += 1 + parts.len();
        let scope = deps
            .scopes
            .get(q.space())
            .ok_or_else(|| format!("no index of the namespace {} was built", q.space()))?;
        let searcher = Searcher {
            store: &deps.store,
            collection: &deps.collection,
            scope,
            reader: &reader,
            config: &config,
        };
        let mut per_variant = Vec::new();
        for variant in Variant::QUALITY {
            let outcome = searcher
                .run(variant, &question, &part_questions)
                .await
                .map_err(|e| format!("{} variant {}: {e}", q.id, variant.name()))?;
            let ctx = context(&outcome.chunks, &deps.titles, settings.context_tokens);
            per_variant.push(Searched {
                variant: variant.name(),
                outcome,
                context: ctx,
                parts: parts.len(),
                agent: None,
            });
            deps.progress.tick(true, 0, 0);
        }
        found.push(per_variant);
    }
    Ok(found)
}

fn make_rows(
    deps: &Deps,
    questions: &[Question],
    searched: &[Vec<Searched>],
    split_usage: &[Usage],
) -> Vec<Row> {
    let mut rows = Vec::new();
    for (qi, q) in questions.iter().enumerate() {
        let wanted = q.documents();
        for s in &searched[qi] {
            let returned = unique(s.outcome.chunks.iter().map(|c| c.document.clone()));
            let used = unique(s.context.used.iter().map(|(_, d)| d.clone()));
            let used_ids: Vec<String> = s.context.used.iter().map(|(id, _)| id.clone()).collect();
            let check = check_supports(q, &deps.corpus, &s.outcome.chunks, &used_ids);
            let share = |n: usize| {
                (check.judgeable > 0).then(|| {
                    f64::from(u32::try_from(n).unwrap_or(u32::MAX))
                        / f64::from(u32::try_from(check.judgeable).unwrap_or(u32::MAX))
                })
            };
            let mut usage = Usage::default();
            if s.variant == "B" {
                usage.plus(&split_usage[qi]);
            }
            rows.push(Row {
                id: q.id.clone(),
                kind: q.kind.clone(),
                source: q.source.clone(),
                split: q.split.clone(),
                variant: s.variant.to_owned(),
                supporting: wanted.iter().cloned().collect(),
                recall_returned: recall(&wanted, &returned),
                recall_context: recall(&wanted, &used),
                returned_docs: returned,
                context_docs: used,
                supports_judgeable: check.judgeable,
                supports_in_context: check.in_context,
                supports_in_returned: check.in_returned,
                chunk_recall_context: share(check.in_context),
                chunk_recall_returned: share(check.in_returned),
                support_ranks: check.ranks,
                returned_chunks: s.outcome.chunks.len(),
                context_chunks: used_ids.len(),
                context_ids: used_ids,
                searches: s.agent.as_ref().map_or(0, |a| a.queries.len()),
                queries: s
                    .agent
                    .as_ref()
                    .map(|a| a.queries.clone())
                    .unwrap_or_default(),
                context_tokens: s.context.tokens,
                facts: s.outcome.facts.len(),
                parts: if s.variant == "B" { s.parts } else { 1 },
                search_us: micros(&s.outcome, "total"),
                phases_us: s
                    .outcome
                    .timings
                    .0
                    .iter()
                    .map(|(n, d)| ((*n).to_owned(), u64::try_from(d.as_micros()).unwrap_or(0)))
                    .collect(),
                answer: String::new(),
                answer_finish: String::new(),
                verdict: "not_judged".to_owned(),
                reason: String::new(),
                calls: usage.calls,
                prompt_tokens: usage.prompt_tokens,
                completion_tokens: usage.completion_tokens,
                reasoning_tokens: usage.reasoning_tokens,
                model_seconds: usage.seconds,
            });
        }
    }
    rows
}

/// The parameters of an answer, a verdict or an agent turn: temperature 0
/// and no seed, or the sampling of a repeat.
fn sampled(settings: &Settings, effort: &str, max_tokens: u32) -> Params {
    let (temperature, seed) = settings.sampling();
    Params {
        effort: effort.to_owned(),
        max_tokens,
        temperature,
        seed,
    }
}

/// One turn of the agent: the model's reply read as a step; when it holds
/// none it is asked again (at temperature 0.3, under its own cache step) up
/// to `attempts` times in all.
async fn agent_turn(
    chat: &Chat,
    prompt: &str,
    base: &Params,
    attempts: u32,
) -> (Option<Step>, Usage) {
    let mut usage = Usage::default();
    for attempt in 1..=attempts.max(1) {
        let (name, params) = if attempt == 1 {
            ("agent".to_owned(), base.clone())
        } else {
            (
                format!("agent-r{attempt}"),
                Params {
                    temperature: 0.3,
                    ..base.clone()
                },
            )
        };
        let Ok(reply) = chat.complete(&name, prompt, &params).await else {
            continue;
        };
        usage.add(&reply);
        if let Some(step) = read_step_text(&reply.text) {
            return (Some(step), usage);
        }
    }
    (None, usage)
}

/// Variant F for one question: the model searches (today's search) at most
/// `agent_searches` times and answers; its passages share one budget.
async fn agent_one(deps: &Deps, q: &Question) -> Res<Searched> {
    let settings = &deps.settings;
    let scope = deps
        .scopes
        .get(q.space())
        .ok_or_else(|| format!("no index of the namespace {} was built", q.space()))?;
    let reader = Reader::outsider();
    let config = search_config(settings);
    let searcher = Searcher {
        store: &deps.store,
        collection: &deps.collection,
        scope,
        reader: &reader,
        config: &config,
    };
    let params = sampled(
        settings,
        &settings.answer_effort,
        settings.answer_max_tokens,
    );
    let mut passages = Passages::default();
    let mut queries: Vec<String> = Vec::new();
    let mut usage = Usage::default();
    let mut answer = String::new();
    let mut finish = "no answer".to_owned();
    for _ in 0..=settings.agent_searches {
        let left = if passages.full {
            0
        } else {
            settings.agent_searches - queries.len()
        };
        let prompt = agent_prompt(
            &q.question,
            &passages.text,
            &queries,
            left,
            settings.answer_words,
        );
        let (step, used) = agent_turn(&deps.chat, &prompt, &params, settings.json_attempts).await;
        usage.plus(&used);
        deps.progress
            .tick(step.is_some(), used.prompt_tokens, used.completion_tokens);
        match step {
            Some(Step::Search(query)) if left > 0 => {
                let vectors = deps
                    .embedder
                    .embed(Role::Query, &[query_text(settings, &query)])
                    .await?;
                let vector = vectors
                    .into_iter()
                    .next()
                    .ok_or_else(|| "no embedding for a search of the agent".to_owned())?;
                let found = searcher
                    .variant_a(&SearchQuestion {
                        text: query.clone(),
                        vector,
                    })
                    .await
                    .map_err(|e| format!("{} agent search: {e}", q.id))?;
                passages.add(&found.chunks, &deps.titles, settings.context_tokens);
                queries.push(query);
            }
            Some(Step::Answer(text)) => {
                answer = text;
                "answer".clone_into(&mut finish);
                break;
            }
            Some(Step::Search(_)) => {
                "searched with none left".clone_into(&mut finish);
                break;
            }
            None => {
                "no step".clone_into(&mut finish);
                break;
            }
        }
    }
    Ok(agent_found(
        passages,
        Agent {
            answer,
            finish,
            queries,
            usage,
        },
    ))
}

/// The search result F is reported as: every chunk its searches returned,
/// and the passages its prompt held at the end.
fn agent_found(passages: Passages, agent: Agent) -> Searched {
    let context = Context {
        text: passages.text.clone(),
        used: passages
            .used
            .iter()
            .map(|c| (c.id.clone(), c.document.clone()))
            .collect(),
        tokens: passages.tokens,
    };
    Searched {
        variant: "F",
        outcome: Outcome {
            chunks: passages.returned,
            facts: Vec::new(),
            seed_names: Vec::new(),
            timings: Timings::default(),
        },
        context,
        parts: 1,
        agent: Some(agent),
    }
}

async fn agent_all(deps: &Deps, questions: &[Question], searched: &mut [Vec<Searched>]) -> Res<()> {
    use futures_util::stream::{self, StreamExt};
    deps.progress
        .phase("agent", u64::try_from(questions.len()).unwrap_or(0));
    let runs: Vec<Res<Searched>> = stream::iter(questions.iter())
        .map(|q| agent_one(deps, q))
        .buffered(deps.settings.chat_parallel * 2)
        .collect()
        .await;
    for (list, run) in searched.iter_mut().zip(runs) {
        list.push(run?);
    }
    Ok(())
}

async fn answer_all(
    deps: &Deps,
    questions: &[Question],
    searched: &[Vec<Searched>],
    rows: &mut [Row],
) -> Res<()> {
    let settings = &deps.settings;
    let params = sampled(
        settings,
        &settings.answer_effort,
        settings.answer_max_tokens,
    );
    let mut jobs: Vec<Job<Result<Reply, CallError>>> = Vec::new();
    let mut slots: Vec<usize> = Vec::new();
    let mut index = 0;
    for (qi, q) in questions.iter().enumerate() {
        for found in &searched[qi] {
            if let Some(agent) = &found.agent {
                // The agent has answered already, turn by turn.
                let row = &mut rows[index];
                charge(row, &agent.usage);
                agent.answer.trim().clone_into(&mut row.answer);
                row.answer_finish.clone_from(&agent.finish);
            } else {
                let prompt = answer_prompt(&q.question, &found.context.text, settings.answer_words);
                let (chat, params) = (deps.chat.clone(), params.clone());
                jobs.push(Box::pin(async move {
                    chat.complete("answer", &prompt, &params).await
                }));
                slots.push(index);
            }
            index += 1;
        }
    }
    deps.progress
        .phase("answer", u64::try_from(jobs.len()).unwrap_or(0));
    let replies = bounded(jobs, settings.chat_parallel * 2, |r| match r {
        Ok(reply) => deps
            .progress
            .tick(true, reply.prompt_tokens, reply.completion_tokens),
        Err(_) => deps.progress.tick(false, 0, 0),
    })
    .await?;
    for (slot, reply) in slots.into_iter().zip(replies) {
        let row = &mut rows[slot];
        match reply {
            Ok(reply) => {
                let mut usage = Usage::default();
                usage.add(&reply);
                charge(row, &usage);
                row.answer = reply.text.trim().to_owned();
                row.answer_finish = reply.finish;
            }
            Err(error) => row.answer_finish = format!("error: {error:?}"),
        }
    }
    Ok(())
}

async fn judge_all(
    deps: &Deps,
    questions: &[Question],
    rows: &mut [Row],
    summary: &mut Summary,
) -> Res<()> {
    let settings = &deps.settings;
    let mut order: Vec<usize> = (0..rows.len()).collect();
    shuffle(&mut order, settings.seed);
    let params = sampled(settings, &settings.judge_effort, settings.judge_max_tokens);
    let by_id: HashMap<&str, &Question> = questions.iter().map(|q| (q.id.as_str(), q)).collect();
    let mut jobs: Vec<Job<Verdicts>> = Vec::new();
    let mut judged: Vec<usize> = Vec::new();
    for &i in &order {
        let row = &rows[i];
        if row.answer.is_empty() {
            continue;
        }
        let Some(q) = by_id.get(row.id.as_str()) else {
            continue;
        };
        judged.push(i);
        jobs.push(Box::pin(json_call(
            deps.chat.clone(),
            "judge",
            judge_prompt(q, &row.answer),
            params.clone(),
            settings.json_attempts,
        )));
    }
    deps.progress
        .phase("judge", u64::try_from(jobs.len()).unwrap_or(0));
    let verdicts = bounded(jobs, settings.chat_parallel * 2, |(r, u)| {
        deps.progress
            .tick(r.is_ok(), u.prompt_tokens, u.completion_tokens);
    })
    .await?;
    for (&i, (result, usage)) in judged.iter().zip(verdicts) {
        let row = &mut rows[i];
        charge(row, &usage);
        if let Some((verdict, reason)) = result.ok().and_then(|values| read_verdict(&values)) {
            row.verdict = verdict;
            row.reason = reason;
        } else {
            "judge_failed".clone_into(&mut row.verdict);
            summary.judge_failed += 1;
        }
    }
    Ok(())
}

/// Runs the questions; `answers` false stops after the searches (the rows
/// then hold retrieval only).
///
/// # Errors
/// A message when a search, an embedding or a task fails.
pub async fn run(deps: &Deps, questions: &[Question], answers: bool) -> Res<(Vec<Row>, Summary)> {
    let (parts_of, split_usage, split_failed) = split_all(deps, questions).await?;
    let vectors = embed_questions(deps, questions, &parts_of).await?;
    let mut searched = search_all(deps, questions, &parts_of, &vectors).await?;
    if answers {
        agent_all(deps, questions, &mut searched).await?;
    }
    let mut rows = make_rows(deps, questions, &searched, &split_usage);
    let mut summary = Summary {
        questions: questions.len(),
        left_out: Vec::new(),
        rows: rows.len(),
        empty_answers: 0,
        judge_failed: 0,
        split_failed,
    };
    if !answers {
        return Ok((rows, summary));
    }
    answer_all(deps, questions, &searched, &mut rows).await?;
    judge_all(deps, questions, &mut rows, &mut summary).await?;
    for row in &mut rows {
        if row.answer.is_empty() {
            summary.empty_answers += 1;
            "wrong".clone_into(&mut row.verdict);
            row.reason = format!("the model gave no answer (finish: {})", row.answer_finish);
        }
    }
    deps.progress.flush();
    Ok((rows, summary))
}

fn charge(row: &mut Row, usage: &Usage) {
    row.calls += usage.calls;
    row.prompt_tokens += usage.prompt_tokens;
    row.completion_tokens += usage.completion_tokens;
    row.reasoning_tokens += usage.reasoning_tokens;
    row.model_seconds += usage.seconds;
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn recall_is_the_share_of_supporting_documents_found() {
        let wanted: BTreeSet<String> = ["a", "b", "c", "d"]
            .iter()
            .map(|s| (*s).to_owned())
            .collect();
        let got = vec!["a".to_owned(), "c".to_owned(), "x".to_owned()];
        assert!((recall(&wanted, &got) - 0.5).abs() < 1e-9);
        assert!((recall(&BTreeSet::new(), &got)).abs() < 1e-9);
    }

    #[test]
    fn documents_are_listed_once_in_order() {
        let docs = ["b", "a", "b", "c", "a"].iter().map(|s| (*s).to_owned());
        assert_eq!(unique(docs), vec!["b", "a", "c"]);
    }

    #[test]
    fn usage_adds_up() {
        let mut total = Usage::default();
        total.add(&Reply {
            prompt_tokens: 10,
            completion_tokens: 5,
            reasoning_tokens: 2,
            seconds: 1.5,
            ..Reply::default()
        });
        let other = total;
        total.plus(&other);
        assert_eq!(
            (total.calls, total.prompt_tokens, total.completion_tokens),
            (2, 20, 10)
        );
        assert!((total.seconds - 3.0).abs() < 1e-9);
    }

    #[tokio::test]
    async fn bounded_returns_results_in_order_and_never_runs_more_than_the_limit() {
        use std::sync::atomic::AtomicUsize;
        let running = Arc::new(AtomicUsize::new(0));
        let peak = Arc::new(AtomicUsize::new(0));
        let mut jobs: Vec<Job<usize>> = Vec::new();
        for i in 0..20_usize {
            let (running, peak) = (Arc::clone(&running), Arc::clone(&peak));
            jobs.push(Box::pin(async move {
                let now = running.fetch_add(1, Ordering::SeqCst) + 1;
                peak.fetch_max(now, Ordering::SeqCst);
                tokio::time::sleep(std::time::Duration::from_millis(5)).await;
                running.fetch_sub(1, Ordering::SeqCst);
                i * 2
            }));
        }
        let results = bounded(jobs, 3, |_| {}).await.expect("results");
        assert_eq!(results, (0..20).map(|i| i * 2).collect::<Vec<_>>());
        assert!(peak.load(Ordering::SeqCst) <= 3);
    }
}
