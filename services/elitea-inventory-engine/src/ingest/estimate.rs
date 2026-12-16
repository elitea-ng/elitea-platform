//! The estimate before a run (#3889): what an ingestion of a source would
//! read and how much model work that is, with no model call.
//!
//! The estimate is the run's own first steps: the same shallow clone, the
//! same selection of files ([`super::prepare`], whitelist, blacklist and the
//! supported extensions), the same comparison with the versions the last
//! completed run recorded (an unchanged file costs nothing), the same
//! model-skip rules ([`crate::extract::skip`]) and the same chunker
//! ([`crate::extract::chunk`]). So its counts are what the run would send to
//! the model, not a guess from the file sizes.
//!
//! The model calls are an upper bound: each chunk is one entity call and one
//! fact call, and each file sent to the model adds at most one relation
//! call. Community labels and embeddings are not counted. A retried call is
//! not counted either.
//!
//! The estimate takes no lease and writes nothing, so it runs beside an
//! ingestion of the same graph. It is bounded as the clone is: by the clone
//! limits and `ELITEA_INVENTORY_CLONE_TIMEOUT_SECONDS`.

use super::source::Source;
use super::{FileToRead, ModelOptions};
use crate::extract::{chunk, skip};
use crate::graph::Graph;
use crate::store::{GraphKey, PgGraphStore};
use elitea_content_source::ContentSource;
use elitea_content_source::git::GitSource;
use elitea_engine_core::errors::{EngineError, ErrorType};
use elitea_engine_core::stream::Context;
use elitea_inventory_core::store::GraphStore as _;
use elitea_repo_ingest::IngestSettings;
use serde_json::{Value, json};
use std::collections::BTreeMap;

/// `ELITEA_INVENTORY_CONFIRM_FILES` when unset.
pub const DEFAULT_CONFIRM_FILES: usize = 2_000;
/// `ELITEA_INVENTORY_CONFIRM_CHUNKS` when unset.
pub const DEFAULT_CONFIRM_CHUNKS: usize = 20_000;

/// The size above which a run needs an explicit confirmation. A run above
/// EITHER number needs it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Threshold {
    /// Files the run reads (new or changed).
    pub files: usize,
    /// Chunks the run sends to the model.
    pub chunks: usize,
}

impl Default for Threshold {
    fn default() -> Self {
        Self {
            files: DEFAULT_CONFIRM_FILES,
            chunks: DEFAULT_CONFIRM_CHUNKS,
        }
    }
}

impl Threshold {
    /// Whether a run of this size needs a confirmation.
    #[must_use]
    pub fn exceeded_by(&self, estimate: &Estimate) -> bool {
        estimate.files > self.files || estimate.chunks > self.chunks
    }
}

/// What one run of a source would do.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct Estimate {
    /// Files the run reads: selected, and new or changed since the last
    /// completed run.
    pub files: usize,
    /// The text of those files, in bytes.
    pub bytes: u64,
    /// Selected files whose version is the one the last run recorded.
    pub unchanged: usize,
    /// Files sent to the model (the others are too small, a licence or a
    /// barrel file).
    pub model_files: usize,
    /// Chunks sent to the model.
    pub chunks: usize,
    /// Model calls, at most: two per chunk and one per file sent.
    pub model_calls: usize,
}

impl Estimate {
    /// Estimate the files a run reads.
    ///
    /// # Errors
    ///
    /// A stop was requested.
    pub fn of_files(
        to_read: &[FileToRead],
        unchanged: usize,
        context: &Context,
    ) -> Result<Self, EngineError> {
        let mut estimate = Self {
            unchanged,
            ..Self::default()
        };
        for file in to_read {
            context.checkpoint()?;
            estimate.files += 1;
            estimate.bytes = estimate
                .bytes
                .saturating_add(u64::try_from(file.text.len()).unwrap_or(u64::MAX));
            if skip::reason(
                &file.text,
                ModelOptions::MIN_FILE_LINES,
                ModelOptions::MIN_FILE_CHARS,
            )
            .is_some()
            {
                continue;
            }
            let chunks = chunk::chunks(&file.path, &file.text).len();
            estimate.model_files += 1;
            estimate.chunks = estimate.chunks.saturating_add(chunks);
            estimate.model_calls = estimate
                .model_calls
                .saturating_add(chunks.saturating_mul(2).saturating_add(1));
        }
        Ok(estimate)
    }

    /// The files the scope selects, changed or not.
    #[must_use]
    pub fn files_selected(&self) -> usize {
        self.files.saturating_add(self.unchanged)
    }

    /// The JSON document an `output_format: json` call answers.
    #[must_use]
    pub fn document(&self, source: &Source, threshold: Threshold) -> Value {
        json!({
            "source": source.name,
            "branch": source.active_branch(),
            "file_patterns": source.whitelist,
            "exclude_patterns": source.blacklist,
            "files_selected": self.files_selected(),
            "files": self.files,
            "unchanged_files": self.unchanged,
            "bytes": self.bytes,
            "model_files": self.model_files,
            "chunks": self.chunks,
            "model_calls": self.model_calls,
            "threshold": {"files": threshold.files, "chunks": threshold.chunks},
            "confirmation_required": threshold.exceeded_by(self),
        })
    }

    /// One sentence with the numbers.
    #[must_use]
    pub fn summary(&self) -> String {
        format!(
            "{} files to read ({}, {} unchanged), {} chunks for the model, at most {} model calls",
            group(self.files),
            human_bytes(self.bytes),
            group(self.unchanged),
            group(self.chunks),
            group(self.model_calls)
        )
    }

    /// The text a call without `output_format: json` answers.
    #[must_use]
    pub fn text(&self, source: &Source, threshold: Threshold) -> String {
        let note = if threshold.exceeded_by(self) {
            format!(
                " This is above the confirmation threshold ({} files or {} chunks): run_ingestion needs confirm=true to run it.",
                group(threshold.files),
                group(threshold.chunks)
            )
        } else {
            String::new()
        };
        format!(
            "Estimate for source {} (branch {}): {}.{note}",
            source.name,
            source.active_branch(),
            self.summary()
        )
    }

    /// The refusal of a run above `threshold` that was not confirmed.
    #[must_use]
    pub fn refusal(&self, source: &Source, threshold: Threshold) -> String {
        format!(
            "The ingestion of source {} was not started: it would read {}. That is above this deployment's confirmation threshold ({} files or {} chunks). Narrow the source's include and exclude patterns, or call run_ingestion again with confirm=true to run it.",
            source.name,
            self.summary(),
            group(threshold.files),
            group(threshold.chunks)
        )
    }
}

/// `12345` as `12,345`.
fn group(value: usize) -> String {
    let digits = value.to_string();
    let mut out = String::with_capacity(digits.len() + digits.len() / 3);
    for (index, digit) in digits.chars().enumerate() {
        if index > 0 && (digits.len() - index).is_multiple_of(3) {
            out.push(',');
        }
        out.push(digit);
    }
    out
}

/// Bytes in the largest unit that keeps the number at or above 1.
fn human_bytes(bytes: u64) -> String {
    const UNITS: [&str; 4] = ["KB", "MB", "GB", "TB"];
    if bytes < 1024 {
        return format!("{bytes} bytes");
    }
    let mut unit = 0;
    // Tenths of the unit, in integers: `value * 10 / 1024` at each step.
    let mut tenths = bytes.saturating_mul(10) / 1024;
    let mut value = bytes / 1024;
    while value >= 1024 && unit + 1 < UNITS.len() {
        tenths = value.saturating_mul(10) / 1024;
        value /= 1024;
        unit += 1;
    }
    format!("{}.{} {}", tenths / 10, tenths % 10, UNITS[unit])
}

/// Estimate a run over a listed source (a checkout): select and compare
/// as the run does, then chunk the files it would read.
///
/// # Errors
///
/// The source cannot be listed, or a stop was requested.
pub async fn estimate_documents<S: ContentSource>(
    source: &Source,
    documents: &S,
    previous: &BTreeMap<String, String>,
    context: &Context,
) -> Result<Estimate, EngineError> {
    // A graph of its own: the comparison removes what changed files said,
    // and nothing of that is kept.
    let mut scratch = Graph::new();
    let (outcome, to_read) =
        super::prepare(&mut scratch, source, documents, previous, context).await?;
    let unchanged = outcome.unchanged;
    let context = context.clone();
    // Chunking parses each code file: CPU work, off the runtime's threads.
    tokio::task::spawn_blocking(move || Estimate::of_files(&to_read, unchanged, &context))
        .await
        .map_err(|join| {
            EngineError::new(
                ErrorType::Runtime,
                format!("the estimate ended abnormally ({join})"),
            )
        })?
}

/// Estimate one run of `source` into the graph `key`: clone, select,
/// compare with the stored versions (none for a full rebuild), chunk.
///
/// # Errors
///
/// The source cannot be cloned; the store cannot be read; or a stop was
/// requested.
pub async fn estimate(
    graphs: &PgGraphStore,
    key: GraphKey,
    source: &Source,
    settings: &IngestSettings,
    full_rebuild: bool,
    context: &Context,
) -> Result<Estimate, EngineError> {
    let repo_config = source.repo_config()?;
    let previous = if full_rebuild {
        BTreeMap::new()
    } else {
        graphs
            .document_versions(key, &source.name)
            .await
            .map_err(|e| super::store_error(&e))?
    };
    context.thinking(format!(
        "[estimate] Estimating an ingestion of {} source {}",
        source.kind.name(),
        source.name
    ));
    let (_scratch, cloned) = super::clone(settings, &repo_config, key, source, context).await?;
    let estimate =
        estimate_documents(source, &GitSource::new(&cloned.path), &previous, context).await?;
    context.thinking(format!("[estimate] {}", estimate.summary()));
    Ok(estimate)
}

#[cfg(test)]
mod tests {
    use super::*;
    use elitea_content_source::Acl;
    use elitea_engine_core::stream::StopSignal;

    fn context() -> Context {
        let (sender, receiver) = tokio::sync::mpsc::unbounded_channel();
        std::mem::forget(receiver);
        Context::new(sender, StopSignal::default())
    }

    fn file(path: &str, text: &str) -> FileToRead {
        FileToRead {
            path: path.to_owned(),
            text: text.to_owned(),
            hash: "h".to_owned(),
            mime: "text/plain".to_owned(),
            acl: Acl::Project,
            bytes: Vec::new(),
        }
    }

    fn source() -> Source {
        let raw = json!({
            "toolkit_id": 5, "type": "github", "name": "repo",
            "github_configuration": {}, "repository": "o/r",
            "file_patterns": "src/*", "branch": "dev",
        });
        Source::parse(Some(&raw), &["github".to_owned()]).unwrap_or_else(|e| panic!("{e:?}"))
    }

    /// A long document: many paragraphs, so the chunker cuts it.
    fn long_text(paragraphs: usize) -> String {
        (0..paragraphs)
            .map(|n| format!("Paragraph {n} describes one part of the service in plain words.\n"))
            .collect::<Vec<_>>()
            .join("\n")
    }

    #[test]
    fn the_chunks_are_the_chunker_s_and_small_files_cost_no_model_call() {
        let long = long_text(200);
        let files = [
            file("docs/long.md", &long),
            file("docs/small.md", "# tiny\n"),
        ];
        let estimate =
            Estimate::of_files(&files, 3, &context()).unwrap_or_else(|e| panic!("{e:?}"));
        let expected = chunk::chunks("docs/long.md", &long).len();
        assert!(expected > 5, "the document is cut: {expected}");
        assert_eq!(estimate.files, 2);
        assert_eq!(estimate.unchanged, 3);
        assert_eq!(estimate.files_selected(), 5);
        assert_eq!(estimate.model_files, 1, "the small file is skipped");
        assert_eq!(estimate.chunks, expected);
        assert_eq!(estimate.model_calls, expected * 2 + 1);
        assert_eq!(
            estimate.bytes,
            u64::try_from(long.len() + "# tiny\n".len()).unwrap_or(u64::MAX)
        );
    }

    #[test]
    fn a_stop_ends_the_estimate() {
        let stop = StopSignal::default();
        let (sender, receiver) = tokio::sync::mpsc::unbounded_channel();
        std::mem::forget(receiver);
        let context = Context::new(sender, stop.clone());
        stop.request();
        let outcome = Estimate::of_files(&[file("a.md", "x")], 0, &context);
        assert!(outcome.is_err());
    }

    #[test]
    fn either_number_above_the_threshold_needs_a_confirmation() {
        let threshold = Threshold {
            files: 10,
            chunks: 100,
        };
        let small = Estimate {
            files: 10,
            chunks: 100,
            ..Estimate::default()
        };
        assert!(!threshold.exceeded_by(&small), "at the threshold is fine");
        for over in [
            Estimate { files: 11, ..small },
            Estimate {
                chunks: 101,
                ..small
            },
        ] {
            assert!(threshold.exceeded_by(&over), "{over:?}");
        }
        assert_eq!(Threshold::default().files, DEFAULT_CONFIRM_FILES);
        assert_eq!(Threshold::default().chunks, DEFAULT_CONFIRM_CHUNKS);
    }

    #[test]
    fn the_answers_name_the_numbers_and_the_way_on() {
        let estimate = Estimate {
            files: 26_037,
            bytes: 272_629_760,
            unchanged: 4,
            model_files: 22_000,
            chunks: 302_000,
            model_calls: 626_000,
        };
        let threshold = Threshold::default();
        let document = estimate.document(&source(), threshold);
        assert_eq!(document["files_selected"], json!(26_041));
        assert_eq!(document["chunks"], json!(302_000));
        assert_eq!(document["branch"], json!("dev"));
        assert_eq!(document["file_patterns"], json!(["src/*"]));
        assert_eq!(document["exclude_patterns"], Value::Null);
        assert_eq!(
            document["threshold"],
            json!({"files": 2_000, "chunks": 20_000})
        );
        assert_eq!(document["confirmation_required"], json!(true));

        let refusal = estimate.refusal(&source(), threshold);
        for needle in [
            "26,037 files",
            "260.0 MB",
            "302,000 chunks",
            "626,000",
            "confirm=true",
        ] {
            assert!(refusal.contains(needle), "{needle}: {refusal}");
        }
        assert!(estimate.text(&source(), threshold).contains("confirm=true"));
        let small = Estimate {
            files: 3,
            bytes: 900,
            ..Estimate::default()
        };
        assert!(!small.text(&source(), threshold).contains("confirm"));
        assert!(small.summary().contains("900 bytes"));
    }

    #[test]
    fn numbers_are_grouped_and_sizes_are_human() {
        assert_eq!(group(0), "0");
        assert_eq!(group(999), "999");
        assert_eq!(group(1_000), "1,000");
        assert_eq!(group(1_234_567), "1,234,567");
        assert_eq!(human_bytes(1023), "1023 bytes");
        assert_eq!(human_bytes(1536), "1.5 KB");
        assert_eq!(human_bytes(5 * 1024 * 1024), "5.0 MB");
    }
}
