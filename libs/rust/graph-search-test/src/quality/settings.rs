//! Every setting of a run, in one JSON file.
//!
//! A file with `"frozen": true` is the one the final split runs on; the run
//! records the SHA-256 of the file's bytes in its rows, so a result names the
//! settings it came from. A setting that is not in the file has the value
//! below, which is also what a first tuning run uses.

use serde::{Deserialize, Serialize};

use super::Res;
use super::cache::digest_hex;

/// The settings.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct Settings {
    /// A name for the run's files.
    pub name: String,
    /// Frozen: the settings of the final split.
    pub frozen: bool,
    /// The chat endpoint, up to and including `/v1`.
    pub chat_url: String,
    /// The chat model.
    pub chat_model: String,
    /// The embedding endpoint, up to and including `/v1`.
    pub embed_url: String,
    /// The embedding model.
    pub embed_model: String,
    /// The vector length of the embedding model.
    pub dimension: u32,
    /// Chat requests at the same time, at most.
    pub chat_parallel: usize,
    /// Embedding requests at the same time.
    pub embed_parallel: usize,
    /// Texts per embedding request.
    pub embed_batch: usize,
    /// The reasoning effort of the extraction.
    pub extract_effort: String,
    /// The most tokens a model writes for one chunk, reasoning included.
    pub extract_max_tokens: u32,
    /// How often a failed or unreadable extraction is asked again.
    pub extract_attempts: u32,
    /// The cosine at or above which two entities of one type merge.
    pub resolve_threshold: f64,
    /// Whether a question is embedded with the instruction of the model.
    pub query_instruction: bool,
    /// The task text of that instruction.
    pub query_task: String,
    /// Chunks a search returns.
    pub top_chunks: usize,
    /// Facts a search returns.
    pub top_facts: usize,
    /// Hits of the seed search.
    pub seed_limit: u64,
    /// Facts one hop reads.
    pub facts_per_hop: u64,
    /// Chunks read for the ranking.
    pub chunk_candidates: usize,
    /// The tokens of passages every answer prompt may hold.
    pub context_tokens: usize,
    /// The words an answer may have, said in the prompt.
    pub answer_words: usize,
    /// The most tokens an answer takes, reasoning included.
    pub answer_max_tokens: u32,
    /// The reasoning effort of the answers and of the question split.
    pub answer_effort: String,
    /// The reasoning effort of the judge.
    pub judge_effort: String,
    /// The most tokens a verdict takes, reasoning included.
    pub judge_max_tokens: u32,
    /// The most parts the model splits a question into (variant B).
    pub split_max_parts: usize,
    /// How often an answer that is not JSON is asked again (split, judge).
    pub json_attempts: u32,
    /// The seed of every shuffle.
    pub seed: u64,
    /// The hops (1 or 2) of the graph search that variant E merges with A.
    pub merge_hops: u8,
    /// The most searches the model of variant F may make for one question.
    pub agent_searches: usize,
    /// A sampling seed for the answers, the verdicts and the agent's turns: a
    /// repeat of the run to measure noise. None: temperature 0, no seed.
    pub sample_seed: Option<u64>,
    /// The temperature of a repeat (used only with `sample_seed`).
    pub sample_temperature: f64,
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            name: "tune".to_owned(),
            frozen: false,
            chat_url: "http://192.168.29.60:30000/v1".to_owned(),
            chat_model: "OpenUncensored/Inkling-2-Mini-Uncensored".to_owned(),
            embed_url: "http://192.168.29.60:9000/v1".to_owned(),
            embed_model: "Qwen/Qwen3-Embedding-4B".to_owned(),
            dimension: 2560,
            chat_parallel: 8,
            embed_parallel: 4,
            embed_batch: 32,
            extract_effort: "low".to_owned(),
            extract_max_tokens: 8000,
            extract_attempts: 3,
            resolve_threshold: 0.9,
            query_instruction: true,
            query_task: "Given a question, retrieve the passages that answer it".to_owned(),
            top_chunks: 10,
            top_facts: 20,
            seed_limit: 10,
            facts_per_hop: 50,
            chunk_candidates: 100,
            context_tokens: 3000,
            answer_words: 120,
            answer_max_tokens: 3000,
            answer_effort: "low".to_owned(),
            judge_effort: "low".to_owned(),
            judge_max_tokens: 3000,
            split_max_parts: 4,
            json_attempts: 3,
            seed: 20_261_225,
            merge_hops: 1,
            agent_searches: 5,
            sample_seed: None,
            sample_temperature: 0.3,
        }
    }
}

impl Settings {
    /// Reads a settings file; the digest is of its bytes.
    ///
    /// # Errors
    /// A message when the file cannot be read or parsed, or when it asks for
    /// something that cannot run.
    pub fn read(path: &std::path::Path) -> Res<(Self, String)> {
        let bytes = std::fs::read(path).map_err(|e| format!("{}: {e}", path.display()))?;
        let settings: Self =
            serde_json::from_slice(&bytes).map_err(|e| format!("{}: {e}", path.display()))?;
        settings.check()?;
        let text = String::from_utf8_lossy(&bytes);
        let digest = digest_hex(&[text.as_ref()]);
        Ok((settings, digest))
    }

    /// The temperature and the seed of the answers, the verdicts and the
    /// agent's turns.
    #[must_use]
    pub fn sampling(&self) -> (f64, Option<u64>) {
        match self.sample_seed {
            Some(seed) => (self.sample_temperature, Some(seed)),
            None => (0.0, None),
        }
    }

    /// Refuses a setting that cannot run.
    ///
    /// # Errors
    /// A message naming the setting.
    pub fn check(&self) -> Res<()> {
        let positive = [
            ("chat_parallel", self.chat_parallel),
            ("embed_parallel", self.embed_parallel),
            ("embed_batch", self.embed_batch),
            ("top_chunks", self.top_chunks),
            ("context_tokens", self.context_tokens),
            ("split_max_parts", self.split_max_parts),
        ];
        for (name, value) in positive {
            if value == 0 {
                return Err(format!("{name} must be above 0"));
            }
        }
        if self.chat_parallel > 8 {
            return Err("chat_parallel is at most 8: the model is shared".to_owned());
        }
        if !(1..=2).contains(&self.merge_hops) {
            return Err("merge_hops is 1 or 2".to_owned());
        }
        if self.dimension == 0 {
            return Err("dimension must be above 0".to_owned());
        }
        for (name, url) in [("chat_url", &self.chat_url), ("embed_url", &self.embed_url)] {
            if !url.starts_with("http://") && !url.starts_with("https://") {
                return Err(format!("{name} must be an http(s) URL"));
            }
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_partial_file_takes_the_rest_from_the_defaults() {
        let s: Settings =
            serde_json::from_str(r#"{"top_chunks": 5, "frozen": true}"#).expect("parse");
        assert_eq!(s.top_chunks, 5);
        assert!(s.frozen);
        assert_eq!(s.chat_parallel, 8);
    }

    #[test]
    fn the_defaults_run() {
        Settings::default().check().expect("defaults");
    }

    #[test]
    fn more_than_eight_requests_are_refused() {
        let s = Settings {
            chat_parallel: 9,
            ..Settings::default()
        };
        assert!(s.check().is_err());
    }

    #[test]
    fn a_repeat_samples_and_a_plain_run_does_not() {
        let (t, seed) = Settings::default().sampling();
        assert!(t.abs() < 1e-9);
        assert_eq!(seed, None);
        let repeat = Settings {
            sample_seed: Some(2),
            ..Settings::default()
        };
        let (t, seed) = repeat.sampling();
        assert!((t - 0.3).abs() < 1e-9);
        assert_eq!(seed, Some(2));
    }

    #[test]
    fn a_zero_is_refused() {
        let s = Settings {
            top_chunks: 0,
            ..Settings::default()
        };
        assert!(s.check().unwrap_err().contains("top_chunks"));
    }
}
