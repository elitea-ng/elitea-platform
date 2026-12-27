//! The progress file: one small JSON file, rewritten every few seconds and at
//! the end of each phase, that says what the run is doing and how long it
//! will take. Read it with `cat` or `jq`.

use std::path::PathBuf;
use std::sync::Mutex;
use std::time::{Instant, SystemTime, UNIX_EPOCH};

use serde_json::json;

/// Seconds between two writes of the file.
const EVERY_SECONDS: u64 = 5;

struct State {
    phase: String,
    done: u64,
    total: u64,
    failed: u64,
    prompt_tokens: u64,
    completion_tokens: u64,
    note: String,
    phase_started: Instant,
    last_write: Option<Instant>,
}

/// The progress of a run.
pub struct Progress {
    path: Option<PathBuf>,
    started: Instant,
    state: Mutex<State>,
}

impl Progress {
    /// A progress that writes to `path` (nowhere when `None`).
    #[must_use]
    pub fn new(path: Option<PathBuf>) -> Self {
        Self {
            path,
            started: Instant::now(),
            state: Mutex::new(State {
                phase: "start".to_owned(),
                done: 0,
                total: 0,
                failed: 0,
                prompt_tokens: 0,
                completion_tokens: 0,
                note: String::new(),
                phase_started: Instant::now(),
                last_write: None,
            }),
        }
    }

    /// A new phase of `total` steps.
    pub fn phase(&self, name: &str, total: u64) {
        if let Ok(mut state) = self.state.lock() {
            name.clone_into(&mut state.phase);
            state.done = 0;
            state.total = total;
            state.failed = 0;
            state.phase_started = Instant::now();
            state.last_write = None;
            self.write(&mut state);
        }
        eprintln!("phase {name}: {total} steps");
    }

    /// A step is done; `ok` false counts it as failed. The tokens are those
    /// the step cost.
    pub fn tick(&self, ok: bool, prompt_tokens: u64, completion_tokens: u64) {
        if let Ok(mut state) = self.state.lock() {
            state.done += 1;
            if !ok {
                state.failed += 1;
            }
            state.prompt_tokens += prompt_tokens;
            state.completion_tokens += completion_tokens;
            let due = state
                .last_write
                .is_none_or(|t| t.elapsed().as_secs() >= EVERY_SECONDS);
            if due {
                self.write(&mut state);
            }
        }
    }

    /// A line for the person who reads the file.
    pub fn note(&self, text: &str) {
        if let Ok(mut state) = self.state.lock() {
            text.clone_into(&mut state.note);
            self.write(&mut state);
        }
    }

    /// Writes the file now.
    pub fn flush(&self) {
        if let Ok(mut state) = self.state.lock() {
            self.write(&mut state);
        }
    }

    fn write(&self, state: &mut State) {
        state.last_write = Some(Instant::now());
        let Some(path) = &self.path else {
            return;
        };
        let phase_seconds = state.phase_started.elapsed().as_secs_f64();
        let rate = if phase_seconds > 0.0 {
            f64::from(u32::try_from(state.done).unwrap_or(u32::MAX)) / phase_seconds
        } else {
            0.0
        };
        let left = state.total.saturating_sub(state.done);
        let eta = if rate > 0.0 {
            f64::from(u32::try_from(left).unwrap_or(u32::MAX)) / rate
        } else {
            0.0
        };
        let updated = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(0, |d| d.as_secs());
        let body = json!({
            "phase": state.phase,
            "done": state.done,
            "total": state.total,
            "failed": state.failed,
            "per_hour": rate * 3600.0,
            "eta_seconds": eta,
            "phase_seconds": phase_seconds,
            "elapsed_seconds": self.started.elapsed().as_secs_f64(),
            "prompt_tokens": state.prompt_tokens,
            "completion_tokens": state.completion_tokens,
            "note": state.note,
            "updated_unix": updated,
        });
        let temp = path.with_extension("tmp");
        if std::fs::write(&temp, body.to_string()).is_ok() {
            let _ = std::fs::rename(&temp, path);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_file_says_what_is_done() {
        let dir = std::env::temp_dir().join(format!("graphtest-progress-{}", std::process::id()));
        std::fs::create_dir_all(&dir).expect("dir");
        let path = dir.join("progress.json");
        let progress = Progress::new(Some(path.clone()));
        progress.phase("extract", 4);
        progress.tick(true, 10, 20);
        progress.tick(false, 1, 2);
        progress.flush();
        let value: serde_json::Value =
            serde_json::from_slice(&std::fs::read(&path).expect("read")).expect("json");
        assert_eq!(value["phase"], "extract");
        assert_eq!(value["done"], 2);
        assert_eq!(value["failed"], 1);
        assert_eq!(value["total"], 4);
        assert_eq!(value["completion_tokens"], 22);
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn no_path_writes_nothing_and_does_not_fail() {
        let progress = Progress::new(None);
        progress.phase("x", 1);
        progress.tick(true, 0, 0);
        progress.flush();
    }
}
