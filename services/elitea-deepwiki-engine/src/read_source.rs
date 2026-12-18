//! `read_source(path, start_line, end_line)` (#3994 L1): one file of the
//! wiki's repository, at the commit the wiki was generated at, read on
//! demand. The reader's code peek and an agent's `wikis_query` call it.
//!
//! * **The reader is Inventory's.** The path rules, the link and binary
//!   checks, the numbering and the byte bounds are
//!   [`elitea_repo_ingest::read`], the module Inventory Ask reads source
//!   files with (#3974). Nothing is reimplemented here.
//! * **The commit.** The caller's `commit_hash` (the manifest of the version
//!   being read), else the commit the wiki's index records (`wikis`); the
//!   repository is fetched AT that commit, by id, at depth 1
//!   ([`elitea_repo_ingest::providers::CloneTarget::at_commit`]), so the
//!   cited lines are the lines the page cites even after the branch moved.
//!   A short or unknown commit reads the branch head and says which commit
//!   it read.
//! * **The credential.** The source toolkit's, in `repo_config`, as the
//!   host expands it for every tool; the git allowlist admits the host
//!   before it is used, as for a generation.
//! * **Nothing is stored.** The checkout of a pinned commit is a scratch
//!   folder kept about ten minutes for the next citation of the same wiki
//!   ([`crate::source_cache`]: shared by concurrent reads, bounded, emptied
//!   at start); any other is removed when the call ends. The file text goes
//!   back in the result only, in the untrusted envelope for a model, and is
//!   never logged.

use crate::config::Settings;
use crate::errors::{EngineError, ErrorType};
use crate::ingest::egress::AdmittedTarget;
use crate::ingest::{self, Admitted};
use crate::runner::Context;
use crate::source_cache::{Checkout, CheckoutCache};
use crate::storage::{ProjectScope, WikiKey};
use elitea_repo_ingest::read::{normalize, numbered, read_text, window};
use serde_json::{Map, Value, json};
use sqlx::PgPool;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::OnceLock;
use std::sync::atomic::{AtomicBool, Ordering};

/// The tool's name.
pub const READ_SOURCE: &str = "read_source";
/// The most lines of context a caller may ask for on each side.
pub const MAX_CONTEXT_LINES: usize = 200;
/// The most lines one answer holds.
pub const MAX_LINES: usize = 600;
/// The most bytes of numbered text one answer holds.
pub const MAX_BYTES: usize = 96 * 1024;
/// The most bytes of one file that are read.
pub const MAX_FILE_BYTES: u64 = 4 * 1024 * 1024;

fn value_error(message: impl Into<String>) -> EngineError {
    EngineError::new(ErrorType::Value, message.into())
}

/// What a call asks for, validated.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SourceRequest {
    /// The file, as the checkout keys it.
    pub path: String,
    pub start_line: Option<usize>,
    pub end_line: Option<usize>,
    /// Lines shown on each side of the range.
    pub context_lines: usize,
    /// The commit to read at, when the caller names it.
    pub commit_hash: Option<String>,
}

/// A whole number argument: `None` when absent or empty, refused below
/// `least` or when not a whole number.
fn number(
    arguments: &Map<String, Value>,
    key: &str,
    least: usize,
) -> Result<Option<usize>, EngineError> {
    let refused = || {
        value_error(if least > 0 {
            format!("{key} must be a positive line number")
        } else {
            format!("{key} must be a whole number of lines")
        })
    };
    let parsed = match arguments.get(key) {
        None | Some(Value::Null) => return Ok(None),
        Some(Value::String(text)) if text.trim().is_empty() => return Ok(None),
        Some(Value::Number(n)) => n.as_u64().and_then(|n| usize::try_from(n).ok()),
        Some(Value::String(text)) => text.trim().parse::<usize>().ok(),
        Some(_) => None,
    };
    parsed.filter(|n| *n >= least).map(Some).ok_or_else(refused)
}

fn line_number(arguments: &Map<String, Value>, key: &str) -> Result<Option<usize>, EngineError> {
    number(arguments, key, 1)
}

/// `path:L12-L30` / `path:12-30` / `path:L7` as the path and its range; the
/// `L` markers are read in the suffix only, so a file name holding `-L` or
/// `:L` is never changed.
fn citation_range(path: &str) -> Option<(&str, usize, Option<usize>)> {
    let (head, tail) = path.rsplit_once(':')?;
    let (start, end) = match tail.split_once('-') {
        Some((start, end)) => (start, Some(end)),
        None => (tail, None),
    };
    let line = |text: &str| text.strip_prefix('L').unwrap_or(text).parse::<usize>().ok();
    let start = line(start)?;
    let end = match end {
        Some(end) => Some(line(end)?),
        None => None,
    };
    (!head.is_empty()).then_some((head, start, end))
}

impl SourceRequest {
    /// The request a call carries. A path may carry its range the way a
    /// citation prints it (`src/app.py:12-30`, `src/app.py:L12-L30`).
    ///
    /// # Errors
    ///
    /// A `ValueError` for a missing or unusable path or line number.
    pub fn parse(arguments: &Map<String, Value>) -> Result<Self, EngineError> {
        let raw = arguments
            .get("path")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .trim()
            .to_owned();
        let mut start_line = line_number(arguments, "start_line")?;
        let mut end_line = line_number(arguments, "end_line")?;
        // A citation's range is always taken off the path; explicit
        // start_line / end_line win over it.
        let path = match citation_range(&raw) {
            Some((head, start, end)) => {
                start_line = start_line.or(Some(start));
                end_line = end_line.or(end);
                head.to_owned()
            }
            None => raw.clone(),
        };
        let path = normalize(&path)
            .ok_or_else(|| value_error(format!("'{path}' is not a path inside the repository")))?;
        let context_lines = number(arguments, "context_lines", 0)?
            .unwrap_or(0)
            .min(MAX_CONTEXT_LINES);
        let commit_hash = arguments
            .get("commit_hash")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|c| !c.is_empty())
            .map(str::to_owned);
        if let (Some(start), Some(end)) = (start_line, end_line)
            && end < start
        {
            return Err(value_error(format!(
                "end_line {end} is before start_line {start}"
            )));
        }
        Ok(Self {
            path,
            start_line,
            end_line,
            context_lines,
            commit_hash,
        })
    }
}

/// The lines read: what the panel shows and the text a model reads.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SourceLines {
    pub path: String,
    /// The commit read.
    pub commit: String,
    /// The range asked for (the citation's).
    pub start_line: usize,
    pub end_line: usize,
    /// The lines returned, with the context.
    pub first_line: usize,
    pub last_line: usize,
    pub total_lines: usize,
    /// The file is larger than what is read of it, or the answer was cut.
    pub truncated: bool,
    pub lines: Vec<String>,
}

impl SourceLines {
    /// The structured result the reader's panel reads.
    #[must_use]
    pub fn to_json(&self) -> Value {
        json!({
            "path": self.path,
            "commit": self.commit,
            "start_line": self.start_line,
            "end_line": self.end_line,
            "first_line": self.first_line,
            "last_line": self.last_line,
            "total_lines": self.total_lines,
            "truncated": self.truncated,
            "lines": self.lines,
        })
    }

    /// The text a model reads: a header, then the numbered lines in the
    /// untrusted envelope, then the citation to copy.
    #[must_use]
    pub fn model_text(&self) -> String {
        // Numbered as Inventory's reader numbers (`read::numbered`); the
        // lines are bounded already, so nothing is cut here.
        let lines: Vec<&str> = self.lines.iter().map(String::as_str).collect();
        let (body, _) = numbered(&lines, 1, lines.len(), usize::MAX);
        let offset = self.first_line.saturating_sub(1);
        let body =
            body.lines()
                .zip(1..)
                .fold(String::new(), |mut out, (line, number): (&str, usize)| {
                    let text = line.split_once('\t').map_or("", |(_, text)| text);
                    let _ = writeln!(out, "{:>6}\t{text}", number + offset);
                    out
                });
        let short = self.commit.get(..12).unwrap_or(&self.commit);
        let mut out = format!(
            "{} lines {}-{} of {} at commit {short}\n",
            self.path, self.first_line, self.last_line, self.total_lines
        );
        out.push_str(&crate::untrusted::wrap(
            crate::untrusted::Source::File,
            Some(&self.path),
            &body,
        ));
        if self.truncated {
            out.push_str("\n[truncated: read a narrower range]");
        }
        let _ = write!(
            out,
            "\nCite it as: <code_source: {}:L{}-L{}>",
            self.path, self.start_line, self.end_line
        );
        out
    }
}

/// The lines of `request` in the checkout at `root` (read at `commit`).
///
/// # Errors
///
/// A missing, linked or binary file; a range outside it.
pub fn read_lines(
    root: &Path,
    commit: &str,
    request: &SourceRequest,
) -> Result<SourceLines, EngineError> {
    let (text, cut_file) = read_text(root, &request.path, MAX_FILE_BYTES)?;
    let all: Vec<&str> = text.lines().collect();
    let total = all.len();
    if total == 0 {
        return Err(EngineError::new(
            ErrorType::FileNotFound,
            format!("'{}' is empty", request.path),
        ));
    }
    let (start, end) = window(
        &request.path,
        total,
        request.start_line,
        request.end_line,
        cut_file,
        MAX_FILE_BYTES,
    )?;
    let first = start.saturating_sub(request.context_lines).max(1);
    let wanted_last = end.saturating_add(request.context_lines).min(total);
    let last = wanted_last.min(first + MAX_LINES - 1);
    let mut lines = Vec::with_capacity(last + 1 - first);
    let mut bytes = 0;
    let mut shown = first.saturating_sub(1);
    for line in &all[first - 1..last] {
        bytes += line.len() + 1;
        if bytes > MAX_BYTES && !lines.is_empty() {
            break;
        }
        lines.push(elitea_repo_ingest::read::cut(line, MAX_BYTES).to_owned());
        shown += 1;
    }
    Ok(SourceLines {
        path: request.path.clone(),
        commit: commit.to_owned(),
        start_line: start,
        end_line: end.min(shown.max(start)),
        first_line: first,
        last_line: shown,
        total_lines: total,
        truncated: cut_file || shown < wanted_last,
        lines,
    })
}

/// The commit the wiki's index records, if any.
async fn indexed_commit(pool: &PgPool, key: &WikiKey) -> Option<String> {
    sqlx::query_scalar::<_, Option<String>>(
        "SELECT commit_hash FROM wikis WHERE project_id = $1 AND wiki_id = $2",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_optional(pool)
    .await
    .ok()
    .flatten()
    .flatten()
    .filter(|c| !c.trim().is_empty())
}

/// Removes a fetch's folder however the fetch ends, unless it is kept.
struct Scratch(Option<PathBuf>);

impl Scratch {
    /// The folder is the checkout's now.
    fn keep(mut self) {
        self.0 = None;
    }
}

impl Drop for Scratch {
    fn drop(&mut self) {
        if let Some(folder) = &self.0 {
            let _ = std::fs::remove_dir_all(folder);
        }
    }
}

/// `read_source`.
///
/// # Errors
///
/// A refused argument set or source, a clone that fails, a file that cannot
/// be read, or the stop line.
pub async fn run(
    arguments: &Map<String, Value>,
    settings: &Settings,
    pool: &PgPool,
    context: &Context,
) -> Result<Value, EngineError> {
    let request = SourceRequest::parse(arguments)?;
    let repo_config = arguments.get("repo_config").cloned().unwrap_or(Value::Null);
    let admitted = match ingest::admit_source(&repo_config, &settings.ingest.git_allowlist)? {
        Admitted::Git(admitted) => admitted,
        Admitted::Artifact(_) => {
            return Err(value_error(
                "this wiki's source is an artifact folder; read_source reads a git repository",
            ));
        }
    };
    let commit = match &request.commit_hash {
        Some(commit) => Some(commit.clone()),
        None => match crate::ask::parse_wiki(arguments) {
            Ok((wiki_id, _)) => {
                let project = ProjectScope::from_arguments(arguments)?;
                indexed_commit(pool, &WikiKey::new(project, wiki_id)).await
            }
            Err(_) => None,
        },
    };
    // A full id pins the read; anything else reads the branch head.
    let admitted = match commit.as_deref() {
        Some(commit) => match admitted.at_commit(commit) {
            Ok(pinned) => pinned,
            Err(_) => ingest::admit(&repo_config, &settings.ingest.git_allowlist)?,
        },
        None => admitted,
    };
    context.checkpoint()?;
    context.thinking(format!(
        "Reading {} at {}",
        request.path,
        admitted.target().revision().map_or_else(
            || admitted.target().branch().to_owned(),
            |c| c.get(..12).unwrap_or(c).to_owned()
        )
    ));
    let project = ProjectScope::from_arguments(arguments).ok();
    // A pinned commit is kept a while, shared by concurrent reads.
    let cached = admitted
        .target()
        .revision()
        .zip(project)
        .map(|(commit, project)| {
            format!(
                "{}|{}|{}|{commit}",
                project.id(),
                admitted.target().url(),
                credential_fingerprint(&admitted)
            )
        });
    let checkout = if let Some(key) = cached {
        let cache = cache(settings);
        let folder = cache.folder();
        cache
            .get_or_fetch(&key, || fetch(admitted, settings, folder, context))
            .await?
    } else {
        let folder = settings
            .ingest
            .scratch_path
            .join(format!("peek-{}", uuid_like()));
        Arc::new(fetch(admitted, settings, folder, context).await?)
    };
    context.checkpoint()?;
    let (root, commit) = (checkout.path.clone(), checkout.commit.clone());
    let read = tokio::task::spawn_blocking(move || read_lines(&root, &commit, &request))
        .await
        .map_err(|_| EngineError::new(ErrorType::Runtime, "the read stopped unexpectedly"))?;
    drop(checkout);
    let lines = read?;
    Ok(json!({
        "success": true,
        "object_type": "message",
        "data": lines.model_text(),
        "source": lines.to_json(),
    }))
}

/// A checkout is shared only between reads made with the same credential:
/// the key carries a digest of the `Authorization` value (never the value),
/// so a toolkit whose credential cannot fetch the repository is never served
/// a tree another toolkit fetched.
fn credential_fingerprint(admitted: &AdmittedTarget) -> String {
    use sha2::{Digest, Sha256};
    let Some(secret) = admitted.target().authorization() else {
        return "anonymous".to_owned();
    };
    let digest = Sha256::digest(secret.expose().as_bytes());
    digest
        .iter()
        .take(16)
        .fold(String::with_capacity(32), |mut out, byte| {
            let _ = write!(out, "{byte:02x}");
            out
        })
}

/// The process's checkout cache, under the scratch path; created (and
/// emptied) on the first read after the engine starts.
fn cache(settings: &Settings) -> &'static CheckoutCache {
    static CACHE: OnceLock<CheckoutCache> = OnceLock::new();
    CACHE.get_or_init(|| {
        CheckoutCache::new(
            settings.ingest.scratch_path.join("peek-cache"),
            crate::source_cache::TTL,
            crate::source_cache::MAX_BYTES,
        )
    })
}

/// Fetch `admitted` into `folder`, stopped by the call's stop. A failed
/// fetch leaves no folder behind.
async fn fetch(
    admitted: AdmittedTarget,
    settings: &Settings,
    folder: PathBuf,
    context: &Context,
) -> Result<Checkout, EngineError> {
    let scratch = Scratch(Some(folder.clone()));
    let cancel = Arc::new(AtomicBool::new(false));
    let stop = context.stop_signal();
    let flag = Arc::clone(&cancel);
    let watcher = tokio::spawn(async move {
        stop.stopped().await;
        flag.store(true, Ordering::Release);
    });
    let cloned = ingest::ingest_admitted(admitted, settings.ingest.limits, &folder, cancel).await;
    watcher.abort();
    context.checkpoint()?;
    let cloned = cloned?;
    // The checkout owns the folder from here: it removes it when dropped.
    scratch.keep();
    Ok(Checkout::new(
        cloned.path.clone(),
        cloned.identity.commit().to_owned(),
        folder,
        cloned.tree.bytes,
    ))
}

/// A name for a scratch directory no other call uses.
fn uuid_like() -> String {
    use std::time::{SystemTime, UNIX_EPOCH};
    static NEXT: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_nanos());
    format!(
        "{}-{nanos}-{}",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::Relaxed)
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    fn args(value: &Value) -> Map<String, Value> {
        value.as_object().cloned().unwrap_or_default()
    }

    #[test]
    fn a_citation_path_carries_its_range() {
        let parsed = SourceRequest::parse(&args(&json!({"path": "./src/app.py:L12-L30"})));
        assert_eq!(
            parsed.ok(),
            Some(SourceRequest {
                path: "src/app.py".into(),
                start_line: Some(12),
                end_line: Some(30),
                context_lines: 0,
                commit_hash: None,
            })
        );
        let parsed = SourceRequest::parse(&args(&json!({
            "path": "src/app.py", "start_line": "3", "end_line": 4, "context_lines": 999,
            "commit_hash": " abc ",
        })));
        assert_eq!(
            parsed
                .as_ref()
                .map(|r| (r.start_line, r.end_line, r.context_lines))
                .ok(),
            Some((Some(3), Some(4), MAX_CONTEXT_LINES))
        );
        assert_eq!(
            parsed.ok().and_then(|r| r.commit_hash).as_deref(),
            Some("abc")
        );
    }

    #[test]
    fn a_file_name_holding_l_markers_is_kept_and_explicit_lines_win() {
        let parsed = SourceRequest::parse(&args(&json!({"path": "src/Read-Lib.py:L3-L9"})));
        assert_eq!(
            parsed
                .as_ref()
                .map(|r| (r.path.as_str(), r.start_line, r.end_line))
                .ok(),
            Some(("src/Read-Lib.py", Some(3), Some(9)))
        );
        let plain = SourceRequest::parse(&args(&json!({"path": "docs/CI-Layout.md"})));
        assert_eq!(
            plain.map(|r| r.path).ok().as_deref(),
            Some("docs/CI-Layout.md")
        );
        let both = SourceRequest::parse(&args(&json!({"path": "src/a.py:L3-L5", "start_line": 4})));
        assert_eq!(
            both.map(|r| (r.path, r.start_line, r.end_line)).ok(),
            Some(("src/a.py".to_owned(), Some(4), Some(5)))
        );
    }

    /// The host sends `context_lines: 0` when the caller names none.
    #[test]
    fn no_context_is_the_default_and_is_accepted() {
        let parsed = SourceRequest::parse(&args(&json!({"path": "a.py", "context_lines": 0})));
        assert_eq!(parsed.map(|r| r.context_lines).ok(), Some(0));
        assert!(
            SourceRequest::parse(&args(&json!({"path": "a.py", "context_lines": -1}))).is_err()
        );
    }

    #[test]
    fn unusable_requests_are_refused() {
        for refused in [
            json!({"path": "../etc/passwd"}),
            json!({"path": ".git/config"}),
            json!({}),
            json!({"path": "a.py", "start_line": 0}),
            json!({"path": "a.py", "start_line": -2}),
            json!({"path": "a.py", "start_line": 9, "end_line": 3}),
        ] {
            assert!(SourceRequest::parse(&args(&refused)).is_err(), "{refused}");
        }
    }

    fn tree(name: &str, text: &str) -> PathBuf {
        let root =
            std::env::temp_dir().join(format!("dw-read-source-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&root);
        std::fs::create_dir_all(root.join("src")).unwrap();
        std::fs::write(root.join("src/app.py"), text).unwrap();
        root
    }

    #[test]
    fn the_range_comes_with_its_context_clamped_to_the_file() {
        let text = (1..=50).fold(String::new(), |mut text, n| {
            let _ = writeln!(text, "line {n}");
            text
        });
        let root = tree("context", &text);
        let request = SourceRequest {
            path: "src/app.py".into(),
            start_line: Some(5),
            end_line: Some(7),
            context_lines: 20,
            commit_hash: None,
        };
        let read = read_lines(&root, "c0ffee", &request).unwrap();
        assert_eq!((read.first_line, read.last_line), (1, 27));
        assert_eq!(
            (read.start_line, read.end_line, read.total_lines),
            (5, 7, 50)
        );
        assert_eq!(read.lines.first().map(String::as_str), Some("line 1"));
        assert_eq!(read.lines.last().map(String::as_str), Some("line 27"));
        assert!(!read.truncated);
        let text = read.model_text();
        assert!(
            text.starts_with("src/app.py lines 1-27 of 50 at commit c0ffee\n"),
            "{text}"
        );
        assert!(
            text.contains("<untrusted source=\"deepwiki:file\""),
            "{text}"
        );
        assert!(text.contains("     5\tline 5\n"), "{text}");
        assert!(
            text.ends_with("Cite it as: <code_source: src/app.py:L5-L7>"),
            "{text}"
        );
        assert_eq!(read.to_json()["lines"].as_array().map(Vec::len), Some(27));
        let _ = std::fs::remove_dir_all(&root);
    }

    #[test]
    fn a_range_past_the_end_or_a_missing_file_is_refused() {
        let root = tree("refused", "a\nb\n");
        let past = SourceRequest {
            path: "src/app.py".into(),
            start_line: Some(9),
            end_line: None,
            context_lines: 0,
            commit_hash: None,
        };
        assert!(read_lines(&root, "c", &past).is_err());
        let missing = SourceRequest {
            path: "src/none.py".into(),
            ..past
        };
        assert!(
            read_lines(&root, "c", &missing)
                .is_err_and(|e| e.error_type == ErrorType::FileNotFound)
        );
        let _ = std::fs::remove_dir_all(&root);
    }
}
