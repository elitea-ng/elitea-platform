//! Live progress of one run (#3924): what the source status row says while
//! the source is `in_progress`.
//!
//! The progress lines a run streams (`Context::thinking`) are custom
//! events, and the host hands each one out once: the first viewer that polls
//! takes it, and a second viewer or a reloaded tab sees nothing. So the run
//! also keeps a [`Progress`] and a [`Reporter`] writes it to the source row
//! (`store::sources::progress`, migration 0011) at most every
//! [`FLUSH_INTERVAL`]. Every viewer reads it back through
//! `get_ingestion_status` and `get_sources_status`.
//!
//! The thinking lines stay as they are: the run's own viewer still gets
//! them, and the conformance tests read them.

use crate::store::{GraphKey, sources};
use serde_json::{Value, json};
use sqlx::postgres::PgPool;
use std::collections::BTreeSet;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant};

/// How often the reporter writes the row (and so the heartbeat moves).
pub const FLUSH_INTERVAL: Duration = Duration::from_secs(3);

/// At most this many files are named as being read now.
pub const CURRENT_FILES: usize = 10;

/// The step a run is in, in the order a run takes them.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Phase {
    /// The clone of the source's branch.
    Clone,
    /// The selection of files and their comparison with the last run.
    Select,
    /// The code parsers.
    Parse,
    /// The model reads each file for entities and facts.
    Extract,
    /// The model reads each file again for the relations between them.
    Relations,
    /// The quality pass prunes self-loops and noisy `related_to` edges.
    Quality,
    /// Community detection over the whole graph.
    Communities,
    /// The model labels and summarises the communities.
    Labels,
    /// Entity embeddings.
    Embeddings,
    /// The graph, the hashes and the status, committed together.
    Commit,
}

impl Phase {
    /// The name the progress object carries (`phase`).
    #[must_use]
    pub const fn name(self) -> &'static str {
        match self {
            Self::Clone => "clone",
            Self::Select => "select",
            Self::Parse => "parse",
            Self::Extract => "extract",
            Self::Relations => "relations",
            Self::Quality => "quality",
            Self::Communities => "communities",
            Self::Labels => "labels",
            Self::Embeddings => "embeddings",
            Self::Commit => "commit",
        }
    }

    /// The progress line (`progress_message`) of the phase.
    const fn sentence(self) -> &'static str {
        match self {
            Self::Clone => "Cloning the source",
            Self::Select => "Selecting files",
            Self::Parse => "Parsing code",
            Self::Extract => "Extracting entities",
            Self::Relations => "Extracting relations",
            Self::Quality => "Checking graph quality",
            Self::Communities => "Detecting communities",
            Self::Labels => "Labelling communities",
            Self::Embeddings => "Generating embeddings",
            Self::Commit => "Saving the graph",
        }
    }
}

/// The model calls and tokens of one run. The gateway model records every
/// answer here (`extract::gateway_model_with_usage`); the usage was dropped
/// before.
#[derive(Debug, Default)]
pub struct UsageMeter {
    calls: AtomicU64,
    prompt_tokens: AtomicU64,
    completion_tokens: AtomicU64,
}

impl UsageMeter {
    /// One answered call, with the usage the gateway reported (if any).
    pub fn record(&self, usage: Option<&elitea_model_client::chat::Usage>) {
        self.calls.fetch_add(1, Ordering::Relaxed);
        if let Some(usage) = usage {
            self.prompt_tokens
                .fetch_add(usage.prompt_tokens, Ordering::Relaxed);
            self.completion_tokens
                .fetch_add(usage.completion_tokens, Ordering::Relaxed);
        }
    }

    /// `(calls, prompt tokens, completion tokens)` so far.
    #[must_use]
    pub fn totals(&self) -> (u64, u64, u64) {
        (
            self.calls.load(Ordering::Relaxed),
            self.prompt_tokens.load(Ordering::Relaxed),
            self.completion_tokens.load(Ordering::Relaxed),
        )
    }
}

#[derive(Debug)]
struct State {
    started: Instant,
    phase: Phase,
    phase_started: Instant,
    /// The seconds each step took so far, in the order they ran (#3980);
    /// a step entered twice adds up.
    phase_seconds: Vec<(Phase, Duration)>,
    files_total: usize,
    files_done: usize,
    /// Of `files_done`, those an earlier attempt's extraction checkpoint
    /// (#3907) answered without a model call: done, but left out of the
    /// pace the time left is estimated from.
    files_reused: usize,
    files_failed: usize,
    /// Every file of the run the model failed on so far, in any step
    /// (#3925): the run marks each incomplete, and the next run reads it
    /// again. Unlike the step counts, it is not reset by a new step.
    failed_files: BTreeSet<String>,
    current: Vec<String>,
}

/// The progress of one run, shared by its steps (cloning shares it).
#[derive(Debug, Clone)]
pub struct Progress {
    state: Arc<Mutex<State>>,
    usage: Arc<UsageMeter>,
    interval: Duration,
}

impl Default for Progress {
    fn default() -> Self {
        Self::new(Arc::default())
    }
}

/// Add `took` to `phase`'s time.
fn add_time(times: &mut Vec<(Phase, Duration)>, phase: Phase, took: Duration) {
    match times.iter_mut().find(|(known, _)| *known == phase) {
        Some((_, total)) => *total += took,
        None => times.push((phase, took)),
    }
}

/// The steps' seconds (tenths), the current step's so far included.
fn seconds_by_phase(state: &State, now: Instant) -> Value {
    let mut times = state.phase_seconds.clone();
    add_time(
        &mut times,
        state.phase,
        now.saturating_duration_since(state.phase_started),
    );
    let tenths = |took: Duration| (took.as_secs_f64() * 10.0).round() / 10.0;
    Value::Object(
        times
            .into_iter()
            .map(|(phase, took)| (phase.name().to_owned(), json!(tenths(took))))
            .collect(),
    )
}

/// A count as JSON's integer.
fn count(value: usize) -> u64 {
    u64::try_from(value).unwrap_or(u64::MAX)
}

impl Progress {
    /// A run's progress, counting the model usage `usage` records.
    #[must_use]
    pub fn new(usage: Arc<UsageMeter>) -> Self {
        let now = Instant::now();
        Self {
            state: Arc::new(Mutex::new(State {
                started: now,
                phase: Phase::Clone,
                phase_started: now,
                phase_seconds: Vec::new(),
                files_total: 0,
                files_done: 0,
                files_reused: 0,
                files_failed: 0,
                failed_files: BTreeSet::new(),
                current: Vec::new(),
            })),
            usage,
            interval: FLUSH_INTERVAL,
        }
    }

    /// The same progress, written every `interval` (a test's shorter one).
    #[must_use]
    pub fn with_interval(mut self, interval: Duration) -> Self {
        self.interval = interval;
        self
    }

    /// The usage meter the run's model records into.
    #[must_use]
    pub fn usage(&self) -> Arc<UsageMeter> {
        Arc::clone(&self.usage)
    }

    fn state(&self) -> std::sync::MutexGuard<'_, State> {
        // A panic while holding the lock leaves plain counters behind; they
        // are still worth showing.
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// The run enters `phase`, over `files_total` files (0: not counted by
    /// file). The file counts start again.
    pub fn phase(&self, phase: Phase, files_total: usize) {
        let mut state = self.state();
        let now = Instant::now();
        let (previous, took) = (
            state.phase,
            now.saturating_duration_since(state.phase_started),
        );
        add_time(&mut state.phase_seconds, previous, took);
        state.phase = phase;
        state.phase_started = now;
        state.files_total = files_total;
        state.files_done = 0;
        state.files_reused = 0;
        state.files_failed = 0;
        state.current.clear();
    }

    /// The phase counts `files_total` files, now that they are known.
    pub fn set_total(&self, files_total: usize) {
        self.state().files_total = files_total;
    }

    /// A file of the phase is being read now. Every file in flight is kept
    /// (in start order); only the snapshot is capped at [`CURRENT_FILES`],
    /// so the list refills as files finish however many run at once.
    pub fn file_started(&self, path: &str) {
        let mut state = self.state();
        if !state.current.iter().any(|p| p == path) {
            state.current.push(path.to_owned());
        }
    }

    /// A file of the phase is done; `failed` when part of it could not be
    /// read (a chunk the model never answered, or a relation call that
    /// failed after every retry): the run counts it once in `failed_files`.
    pub fn file_finished(&self, path: &str, failed: bool) {
        let mut state = self.state();
        state.current.retain(|p| p != path);
        state.files_done += 1;
        if failed {
            state.files_failed += 1;
            state.failed_files.insert(path.to_owned());
        }
    }

    /// A file of the phase is done without a model call: an earlier
    /// attempt's checkpoint (#3907) answered it. It counts as done, but not
    /// in the pace of the time left.
    pub fn file_reused(&self) {
        let mut state = self.state();
        state.files_done += 1;
        state.files_reused += 1;
    }

    /// The progress object (`sources.progress`).
    #[must_use]
    pub fn snapshot(&self) -> Value {
        self.snapshot_at(Instant::now())
    }

    fn snapshot_at(&self, now: Instant) -> Value {
        let state = self.state();
        let (calls, prompt_tokens, completion_tokens) = self.usage.totals();
        let phase_elapsed = now.saturating_duration_since(state.phase_started);
        json!({
            "phase": state.phase.name(),
            "files_total": count(state.files_total),
            "files_done": count(state.files_done),
            "files_failed": count(state.files_failed),
            "failed_files": count(state.failed_files.len()),
            "current_files": state.current.iter().take(CURRENT_FILES).collect::<Vec<_>>(),
            "calls": calls,
            "prompt_tokens": prompt_tokens,
            "completion_tokens": completion_tokens,
            "elapsed_seconds": now.saturating_duration_since(state.started).as_secs(),
            "phase_elapsed_seconds": phase_elapsed.as_secs(),
            "phase_seconds": seconds_by_phase(&state, now),
            "eta_seconds": eta(
                phase_elapsed,
                state.files_done - state.files_reused,
                state.files_total - state.files_reused,
            )
                .as_ref()
                .map(Duration::as_secs),
        })
    }

    /// The seconds each step of the run took, the current one so far, in
    /// the order they ran (#3980): `{"extract": 5110.2, "communities": …}`.
    #[must_use]
    pub fn phase_seconds(&self) -> Value {
        seconds_by_phase(&self.state(), Instant::now())
    }

    /// The progress line (`sources.progress_message`).
    #[must_use]
    pub fn message(&self) -> String {
        let state = self.state();
        let sentence = state.phase.sentence();
        if state.files_total == 0 {
            format!("{sentence}...")
        } else {
            format!(
                "{sentence}: {}/{} files",
                state.files_done, state.files_total
            )
        }
    }

    /// Write this progress to the source row of `toolkit_id` now and every
    /// interval after, until the returned reporter drops.
    #[must_use]
    pub fn report(&self, pool: PgPool, key: GraphKey, toolkit_id: String) -> Reporter {
        let progress = self.clone();
        let task = tokio::spawn(async move {
            let mut tick = tokio::time::interval(progress.interval);
            tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
            let mut failing = false;
            loop {
                tick.tick().await;
                let written = sources::progress(
                    &pool,
                    key,
                    &toolkit_id,
                    &progress.message(),
                    &progress.snapshot(),
                )
                .await;
                match written {
                    // Progress is a view; the run goes on without it. The
                    // first failure of a streak is a warning (the row and its
                    // heartbeat stop moving for every viewer); the rest of
                    // the streak is debug, so a long outage is not a flood.
                    Err(error) if !failing => {
                        failing = true;
                        tracing::warn!(%error, toolkit_id = %toolkit_id, "the ingestion progress was not written; viewers see it frozen until a write succeeds");
                    }
                    Err(error) => {
                        tracing::debug!(%error, "the ingestion progress was not written");
                    }
                    Ok(_) if failing => {
                        failing = false;
                        tracing::info!(toolkit_id = %toolkit_id, "the ingestion progress is written again");
                    }
                    Ok(_) => {}
                }
            }
        });
        Reporter { task }
    }
}

/// The time left in a phase at the pace so far: the phase's elapsed time
/// over the files done, times the files left. `None` before the first file
/// is done, and for a phase not counted by file.
fn eta(elapsed: Duration, done: usize, total: usize) -> Option<Duration> {
    if done == 0 || total <= done {
        return None;
    }
    let per_file = elapsed / u32::try_from(done).ok()?;
    per_file.checked_mul(u32::try_from(total - done).ok()?)
}

/// The task that writes a run's progress; it stops when this drops.
#[derive(Debug)]
pub struct Reporter {
    task: tokio::task::JoinHandle<()>,
}

impl Drop for Reporter {
    fn drop(&mut self) {
        self.task.abort();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_snapshot_counts_files_and_tokens_and_estimates_the_time_left() {
        let usage = Arc::new(UsageMeter::default());
        let progress = Progress::new(Arc::clone(&usage));
        assert_eq!(progress.message(), "Cloning the source...");

        progress.phase(Phase::Extract, 4);
        progress.file_started("a.md");
        progress.file_started("b.md");
        progress.file_started("a.md");
        usage.record(Some(&elitea_model_client::chat::Usage {
            prompt_tokens: 100,
            completion_tokens: 20,
            ..Default::default()
        }));
        usage.record(None);
        progress.file_finished("a.md", false);
        progress.file_finished("c.md", true);

        let phase_started = progress.state().phase_started;
        let snapshot = progress.snapshot_at(phase_started + Duration::from_secs(10));
        assert_eq!(snapshot["phase"], json!("extract"));
        assert_eq!(snapshot["files_total"], json!(4));
        assert_eq!(snapshot["files_done"], json!(2));
        assert_eq!(snapshot["files_failed"], json!(1));
        assert_eq!(snapshot["failed_files"], json!(1));
        assert_eq!(snapshot["current_files"], json!(["b.md"]));
        assert_eq!(snapshot["calls"], json!(2));
        assert_eq!(snapshot["prompt_tokens"], json!(100));
        assert_eq!(snapshot["completion_tokens"], json!(20));
        assert_eq!(snapshot["phase_elapsed_seconds"], json!(10));
        // 10 s for 2 files: 5 s a file, 2 files left.
        assert_eq!(snapshot["eta_seconds"], json!(10));
        assert_eq!(progress.message(), "Extracting entities: 2/4 files");

        // A file that fails in two steps is one failed file of the run.
        progress.phase(Phase::Relations, 2);
        progress.file_finished("c.md", true);
        progress.file_finished("d.md", true);
        assert_eq!(progress.snapshot()["files_failed"], json!(2));
        assert_eq!(progress.snapshot()["failed_files"], json!(2));

        // A new phase counts its own files; the tokens and the run's failed
        // files run on.
        progress.phase(Phase::Communities, 0);
        let snapshot = progress.snapshot();
        assert_eq!(snapshot["files_done"], json!(0));
        assert_eq!(snapshot["files_failed"], json!(0));
        assert_eq!(snapshot["failed_files"], json!(2));
        assert_eq!(snapshot["eta_seconds"], Value::Null);
        assert_eq!(snapshot["prompt_tokens"], json!(100));
        assert_eq!(progress.message(), "Detecting communities...");
    }

    // #3980: each step's time is in the snapshot, in run order, the current
    // step's so far; a step entered twice adds up.
    #[test]
    fn the_snapshot_times_each_step() {
        let progress = Progress::default();
        progress.phase(Phase::Extract, 0);
        progress.phase(Phase::Quality, 0);
        progress.phase(Phase::Communities, 0);
        progress.phase(Phase::Quality, 0);
        let phase_started = progress.state().phase_started;
        let snapshot = progress.snapshot_at(phase_started + Duration::from_millis(2_500));
        let Value::Object(times) = &snapshot["phase_seconds"] else {
            panic!("phase_seconds is an object: {snapshot}");
        };
        let names: Vec<&str> = times.keys().map(String::as_str).collect();
        assert_eq!(names, ["clone", "extract", "quality", "communities"]);
        // The current step (quality, again) counts its 2.5 s so far.
        assert!(times["quality"].as_f64().unwrap() >= 2.5);
        assert_eq!(
            progress
                .phase_seconds()
                .as_object()
                .map(serde_json::Map::len),
            Some(4)
        );
    }

    // A file a checkpoint answered (#3907) counts as done, but the time
    // left is paced by the files the model read.
    #[test]
    fn reused_files_count_as_done_but_not_in_the_pace() {
        let progress = Progress::default();
        progress.phase(Phase::Extract, 0);
        for _ in 0..6 {
            progress.file_reused();
        }
        progress.set_total(10);
        let phase_started = progress.state().phase_started;
        let snapshot = progress.snapshot_at(phase_started + Duration::from_secs(10));
        assert_eq!(snapshot["files_done"], json!(6));
        assert_eq!(snapshot["eta_seconds"], Value::Null, "no file read yet");
        progress.file_finished("a.md", false);
        let snapshot = progress.snapshot_at(phase_started + Duration::from_secs(10));
        assert_eq!(snapshot["files_done"], json!(7));
        // 10 s for the one file read, 3 files left.
        assert_eq!(snapshot["eta_seconds"], json!(30));
        assert_eq!(progress.message(), "Extracting entities: 7/10 files");
        progress.phase(Phase::Relations, 2);
        assert_eq!(progress.snapshot()["files_done"], json!(0));
    }

    #[test]
    fn at_most_ten_files_are_named_and_the_list_refills() {
        let progress = Progress::default();
        progress.phase(Phase::Extract, 20);
        for n in 0..15 {
            progress.file_started(&format!("f{n}"));
        }
        assert_eq!(
            progress.snapshot()["current_files"]
                .as_array()
                .map(Vec::len),
            Some(CURRENT_FILES)
        );
        // Ten finish while five are still in flight: those five are named.
        for n in 0..10 {
            progress.file_finished(&format!("f{n}"), false);
        }
        assert_eq!(
            progress.snapshot()["current_files"],
            json!(["f10", "f11", "f12", "f13", "f14"])
        );
    }

    #[test]
    fn no_estimate_before_the_first_file_or_after_the_last() {
        let ten = Duration::from_secs(10);
        assert_eq!(eta(ten, 0, 5), None);
        assert_eq!(eta(ten, 5, 5), None);
        assert_eq!(eta(ten, 1, 0), None);
        assert_eq!(eta(ten, 1, 4), Some(Duration::from_secs(30)));
    }
}
