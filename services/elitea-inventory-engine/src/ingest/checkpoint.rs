//! Extraction checkpoints within a run (#3907): each file's model results
//! are kept as soon as they exist ([`crate::store::checkpoints`]), and a
//! file kept by an earlier attempt is not sent to the model again.
//!
//! A checkpoint is a saving, never a requirement: a store failure here is
//! logged and the run goes on (the next attempt then pays for that file
//! again). A file whose extraction had failed chunks is never kept, so the
//! next run reads it again.

use crate::extract::{self, ModelExtraction};
use crate::store::GraphKey;
use crate::store::checkpoints::{self, Scope, Staged};
use elitea_inventory_core::ingest::FileToRead;
use serde_json::Value;
use sqlx::postgres::PgPool;
use std::collections::{HashMap, HashSet};
use std::sync::Mutex;
use std::sync::atomic::{AtomicUsize, Ordering};

/// The checkpoints one run reads and writes.
#[derive(Debug)]
pub struct Checkpoints {
    pool: PgPool,
    scope: Scope,
    staged: HashMap<String, Staged>,
    /// Files whose extraction had failed chunks in this run: nothing of
    /// theirs is kept.
    incomplete: Mutex<HashSet<String>>,
    reused: AtomicUsize,
}

impl Checkpoints {
    /// The checkpoints of `to_read` for a run of `source_name` with the
    /// extraction model `model_key`; `rebuild` for a `full_rebuild`.
    pub async fn open(
        pool: &PgPool,
        key: GraphKey,
        source_name: &str,
        model_key: &str,
        rebuild: bool,
        to_read: &[FileToRead],
    ) -> Self {
        let scope = Scope {
            key,
            source_name: source_name.to_owned(),
            model_key: model_key.to_owned(),
            prompt_version: extract::PROMPT_VERSION.to_owned(),
            rebuild,
        };
        let files: Vec<(&str, &str)> = to_read
            .iter()
            .map(|file| (file.path.as_str(), file.hash.as_str()))
            .collect();
        let staged = match checkpoints::begin(pool, &scope).await {
            Ok(()) => checkpoints::lookup(pool, &scope, &files).await,
            Err(error) => Err(error),
        }
        .unwrap_or_else(|error| {
            tracing::warn!(%error, "the extraction checkpoints were not read; every file is extracted");
            HashMap::new()
        });
        Self {
            pool: pool.clone(),
            scope,
            staged,
            incomplete: Mutex::new(HashSet::new()),
            reused: AtomicUsize::new(0),
        }
    }

    /// The extraction an earlier attempt kept of `path` (at the version
    /// this run read: the lookup matched it).
    pub fn extraction(&self, path: &str) -> Option<ModelExtraction> {
        let found = self
            .staged
            .get(path)?
            .extraction
            .as_ref()
            .and_then(extract::extraction_from_value)
            .filter(|extraction| extraction.failed_chunks == 0);
        if found.is_some() {
            self.reused.fetch_add(1, Ordering::Relaxed);
        }
        found
    }

    /// How many files' extractions this run reused.
    pub fn reused(&self) -> usize {
        self.reused.load(Ordering::Relaxed)
    }

    /// Keep the extraction of `path` at `version`, unless it had failed
    /// chunks: then nothing of the file is kept this run.
    pub async fn keep_extraction(&self, path: &str, version: &str, extraction: &ModelExtraction) {
        if extraction.failed_chunks > 0 {
            if let Ok(mut incomplete) = self.incomplete.lock() {
                incomplete.insert(path.to_owned());
            }
            return;
        }
        let value = extract::extraction_to_value(extraction);
        if let Err(error) =
            checkpoints::put_extraction(&self.pool, &self.scope, path, version, &value).await
        {
            tracing::warn!(%error, %path, "the file's extraction checkpoint was not written");
        }
    }

    /// The answer an earlier attempt kept to `path`'s relation prompt,
    /// when that prompt hashes to `prompt`.
    pub fn relations(&self, path: &str, prompt: &str) -> Option<Vec<Value>> {
        let (kept, answer) = self.staged.get(path)?.relations.as_ref()?;
        if kept != prompt || self.is_incomplete(path) {
            return None;
        }
        answer.as_array().cloned()
    }

    /// Keep the answer to `path`'s relation prompt (hashing to `prompt`),
    /// unless the file's extraction had failed chunks.
    pub async fn keep_relations(&self, path: &str, version: &str, prompt: &str, answer: &[Value]) {
        if self.is_incomplete(path) {
            return;
        }
        let answer = Value::Array(answer.to_vec());
        if let Err(error) =
            checkpoints::put_relations(&self.pool, &self.scope, path, version, prompt, &answer)
                .await
        {
            tracing::warn!(%error, %path, "the file's relation checkpoint was not written");
        }
    }

    fn is_incomplete(&self, path: &str) -> bool {
        self.incomplete
            .lock()
            .is_ok_and(|incomplete| incomplete.contains(path))
    }
}
