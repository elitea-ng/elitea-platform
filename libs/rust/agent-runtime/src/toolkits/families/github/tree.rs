//! Repository file listings over GitHub's `git/trees` answers (issue #4116).
//!
//! A recursive tree's size follows the repository, not the request: a
//! 28,000-file monorepo answers about 9 MB. So the answer is never buffered
//! whole. It is parsed as it streams, one tree entry at a time, and the
//! limits apply to what the listing keeps (the files it returns and their
//! characters), not to GitHub's raw bytes. What the listing holds in memory
//! is the projection plus one entry, whatever the answer's size.
//!
//! A folder lists its own subtree: the path is walked one level at a time
//! (`git/trees/{sha}`, not recursive), and only the folder's tree is read
//! recursively. When GitHub truncates a recursive answer (over its own
//! entry or size limit), the listing falls back to reading that tree one
//! level at a time and each sub-folder recursively.

use std::fmt;
use std::io::{self, Read};
use std::time::{Duration, Instant};

use serde::Deserialize;
use serde::de::{self, DeserializeSeed, Deserializer, IgnoredAny, MapAccess, SeqAccess, Visitor};
use serde_json::{Value, json};
use tokio::sync::mpsc;

use elitea_connectors::github::client::{GitHubRest, map_transport_error};
use elitea_connectors::transport::Response;

use super::client::{
    GitHubClientError, GitHubListingError, GitHubRequestKind, invalid_response,
    validate_response_path,
};

/// The most files one listing returns.
pub(super) const MAX_PROJECTED_FILES: usize = 10_000;
/// The most characters of the JSON list one listing returns.
pub(super) const MAX_PROJECTED_FILE_CHARS: usize = 200_000;
/// The room a cut listing keeps, inside [`MAX_PROJECTED_FILE_CHARS`], for the
/// words that say it is cut (#4246).
const CUT_NOTICE_CHARS: usize = 1_000;
/// The most entries one tree answer may hold. GitHub itself truncates a
/// recursive tree at 100,000 entries; more is a broken or hostile answer.
const MAX_TREE_ENTRIES: usize = 100_000;
/// The raw bytes one tree answer may stream. Not a listing limit (those
/// apply to the projection): a guard against a broken or hostile answer
/// that never ends. GitHub's 100,000-entry truncation keeps a real answer
/// near 30 MB.
pub(super) const MAX_TREE_STREAM_BYTES: usize = 128 * 1_024 * 1_024;
/// The most tree reads one listing makes (the path walk, and the per-folder
/// reads after GitHub truncated an answer).
pub(super) const MAX_TREE_READS: usize = 256;
/// The body chunks in flight between the network and the parser.
const CHUNKS_IN_FLIGHT: usize = 8;
/// The longest JSON string one tree answer may hold. The parser buffers a
/// string whole before its value is checked, so a broken or hostile answer
/// with a huge `path` is stopped here, as it streams. GitHub's longest
/// strings (a path, an API URL) are far shorter.
const MAX_TREE_STRING_BYTES: usize = 64 * 1_024;
/// The time one tree read may take, body included.
const TREE_READ_TIMEOUT: Duration = Duration::from_secs(120);
/// The longest wait for the next body chunk of a tree read.
const TREE_READ_IDLE: Duration = Duration::from_secs(30);
/// The time one listing may take, every tree read included.
pub(super) const MAX_LISTING_TIME: Duration = Duration::from_secs(300);

/// What a recursive tree read keeps: the listing so far, shared by every
/// read of one listing.
#[derive(Debug, Default)]
pub(super) struct FileListing {
    files: Vec<String>,
    chars: usize,
    blobs: usize,
    over: bool,
    /// Set for a listing over its limits: whether `blobs` is every file.
    counted_all: bool,
}

impl FileListing {
    /// Whether the listing is past its limits (it keeps the files that fit
    /// and only counts the rest).
    pub(super) const fn over(&self) -> bool {
        self.over
    }

    /// The listing as the tool answers it: the paths, or, when they do not
    /// all fit, the first of them with how many there are and how to get the
    /// rest (#4246). `directory` is the folder listed, `""` for the branch.
    pub(super) fn into_value(mut self, directory: &str) -> Value {
        if !self.over {
            return Value::Array(self.files.into_iter().map(Value::String).collect());
        }
        while self.chars > MAX_PROJECTED_FILE_CHARS - CUT_NOTICE_CHARS {
            let Some(last) = self.files.pop() else { break };
            self.chars = self
                .chars
                .saturating_sub(encoded_chars(&last).saturating_add(1));
        }
        let shown = self.files.len();
        let total = if self.counted_all {
            format!("{}", self.blobs)
        } else {
            format!("at least {}", self.blobs)
        };
        let (place, narrower) = if directory.is_empty() {
            ("on this branch", "a folder")
        } else {
            ("in this folder", "a sub-folder")
        };
        json!({
            "files": self.files,
            "truncated": true,
            "files_shown": shown,
            "files_counted": self.blobs,
            "message": format!(
                "The list is cut: it shows the first {shown} of {total} files {place}. Do not repeat the call. To get the rest, list {narrower} with get_files_from_directory, or find files with search_code."
            ),
        })
    }

    fn mark(&self) -> (usize, usize, usize) {
        (self.files.len(), self.chars, self.blobs)
    }

    fn rollback(&mut self, (files, chars, blobs): (usize, usize, usize)) {
        self.files.truncate(files);
        self.chars = chars;
        self.blobs = blobs;
    }

    fn add(&mut self, path: String) -> Result<(), GitHubClientError> {
        self.blobs = self.blobs.saturating_add(1);
        if self.over {
            return Ok(());
        }
        validate_response_path(&path)?;
        let encoded = encoded_chars(&path);
        // `[`, `]`, and a comma before every path but the first.
        let chars = self
            .chars
            .max(2)
            .saturating_add(encoded)
            .saturating_add(usize::from(!self.files.is_empty()));
        if self.blobs > MAX_PROJECTED_FILES || chars > MAX_PROJECTED_FILE_CHARS {
            self.over = true;
            return Ok(());
        }
        self.chars = chars;
        self.files.push(path);
        Ok(())
    }
}

/// The characters of `path` as a JSON string.
fn encoded_chars(path: &str) -> usize {
    Value::from(path).to_string().chars().count()
}

/// What one tree read looks for. Owned: the parser runs on its own thread
/// and hands it back.
enum Projection {
    /// Every file, under `prefix` (the tree's folder: `""` or ending `/`).
    /// `folders` collects the tree's sub-folders when the read is one level.
    Files {
        prefix: String,
        listing: FileListing,
        folders: Option<Vec<(String, String)>>,
    },
    /// The entry named `segment`: a folder's tree sha, or `NotFolder`.
    Lookup {
        segment: String,
        found: Option<Lookup>,
    },
}

#[derive(Debug, PartialEq, Eq)]
enum Lookup {
    Folder(String),
    NotFolder,
    Submodule,
}

/// One entry of GitHub's `tree` array; every other field is skipped.
#[derive(Deserialize)]
struct TreeEntry {
    path: String,
    #[serde(rename = "type")]
    kind: String,
    #[serde(default)]
    sha: Option<String>,
}

/// Why the parser stopped before the end of the answer.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Stop {
    Limit,
    Invalid,
}

/// The state the parser fills while the answer streams.
struct TreeRead {
    projection: Projection,
    truncated: Option<bool>,
    /// Whether the answer held its `tree` array: one without it is not a
    /// tree, not an empty one.
    seen_tree: bool,
    entries: usize,
    stop: Option<Stop>,
}

impl TreeRead {
    const fn new(projection: Projection) -> Self {
        Self {
            projection,
            truncated: None,
            seen_tree: false,
            entries: 0,
            stop: None,
        }
    }

    fn accept(&mut self, entry: &TreeEntry) -> Result<(), Stop> {
        self.entries = self.entries.saturating_add(1);
        if self.entries > MAX_TREE_ENTRIES {
            return Err(Stop::Limit);
        }
        if !matches!(entry.kind.as_str(), "blob" | "tree" | "commit") {
            return Err(Stop::Invalid);
        }
        validate_response_path(&entry.path).map_err(|_| Stop::Invalid)?;
        match &mut self.projection {
            Projection::Files {
                prefix,
                listing,
                folders,
            } => match entry.kind.as_str() {
                "blob" => listing
                    .add(format!("{prefix}{}", entry.path))
                    .map_err(|_| Stop::Invalid),
                "tree" => {
                    if let Some(folders) = folders {
                        let sha = valid_sha(entry.sha.as_deref()).ok_or(Stop::Invalid)?;
                        folders.push((format!("{prefix}{}/", entry.path), sha));
                    }
                    Ok(())
                }
                _ => Ok(()),
            },
            Projection::Lookup { segment, found } => {
                if found.is_none() && entry.path == *segment {
                    *found = Some(match entry.kind.as_str() {
                        "tree" => {
                            Lookup::Folder(valid_sha(entry.sha.as_deref()).ok_or(Stop::Invalid)?)
                        }
                        "commit" => Lookup::Submodule,
                        _ => Lookup::NotFolder,
                    });
                }
                Ok(())
            }
        }
    }
}

fn valid_sha(sha: Option<&str>) -> Option<String> {
    sha.filter(|sha| {
        matches!(sha.len(), 40 | 64) && sha.bytes().all(|byte| byte.is_ascii_hexdigit())
    })
    .map(str::to_ascii_lowercase)
}

struct TreeSeed<'r>(&'r mut TreeRead);

impl<'de> DeserializeSeed<'de> for TreeSeed<'_> {
    type Value = ();

    fn deserialize<D: Deserializer<'de>>(self, deserializer: D) -> Result<(), D::Error> {
        deserializer.deserialize_map(self)
    }
}

impl<'de> Visitor<'de> for TreeSeed<'_> {
    type Value = ();

    fn expecting(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("a GitHub tree object")
    }

    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<(), A::Error> {
        while let Some(key) = map.next_key::<String>()? {
            match key.as_str() {
                "truncated" => self.0.truncated = Some(map.next_value::<bool>()?),
                "tree" => {
                    map.next_value_seed(EntriesSeed(&mut *self.0))?;
                    self.0.seen_tree = true;
                }
                _ => {
                    map.next_value::<IgnoredAny>()?;
                }
            }
        }
        Ok(())
    }
}

struct EntriesSeed<'r>(&'r mut TreeRead);

impl<'de> DeserializeSeed<'de> for EntriesSeed<'_> {
    type Value = ();

    fn deserialize<D: Deserializer<'de>>(self, deserializer: D) -> Result<(), D::Error> {
        deserializer.deserialize_seq(self)
    }
}

impl<'de> Visitor<'de> for EntriesSeed<'_> {
    type Value = ();

    fn expecting(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("a GitHub tree entry list")
    }

    fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<(), A::Error> {
        while let Some(entry) = seq.next_element::<TreeEntry>()? {
            if let Err(stop) = self.0.accept(&entry) {
                self.0.stop = Some(stop);
                return Err(de::Error::custom("tree read stopped"));
            }
        }
        Ok(())
    }
}

/// The body's chunks as a blocking reader, for the parser's thread.
struct ChunkReader {
    chunks: mpsc::Receiver<Vec<u8>>,
    current: Vec<u8>,
    offset: usize,
    strings: StringGuard,
}

/// Tracks the JSON string being read, so one over
/// [`MAX_TREE_STRING_BYTES`] stops the read before the parser buffers it.
#[derive(Default)]
struct StringGuard {
    in_string: bool,
    escaped: bool,
    length: usize,
}

impl StringGuard {
    /// `false` once a string is over the limit.
    fn scan(&mut self, bytes: &[u8]) -> bool {
        for &byte in bytes {
            if !self.in_string {
                if byte == b'"' {
                    self.in_string = true;
                    self.length = 0;
                }
                continue;
            }
            if self.escaped {
                self.escaped = false;
            } else if byte == b'\\' {
                self.escaped = true;
            } else if byte == b'"' {
                self.in_string = false;
                continue;
            }
            self.length = self.length.saturating_add(1);
            if self.length > MAX_TREE_STRING_BYTES {
                return false;
            }
        }
        true
    }
}

impl ChunkReader {
    fn new(chunks: mpsc::Receiver<Vec<u8>>) -> Self {
        Self {
            chunks,
            current: Vec::new(),
            offset: 0,
            strings: StringGuard::default(),
        }
    }
}

impl Read for ChunkReader {
    fn read(&mut self, buffer: &mut [u8]) -> io::Result<usize> {
        while self.offset >= self.current.len() {
            match self.chunks.blocking_recv() {
                Some(chunk) => {
                    self.current = chunk;
                    self.offset = 0;
                }
                None => return Ok(0),
            }
        }
        let available = &self.current[self.offset..];
        let count = available.len().min(buffer.len());
        if !self.strings.scan(&available[..count]) {
            return Err(io::Error::other("a tree answer string is over its limit"));
        }
        buffer[..count].copy_from_slice(&available[..count]);
        self.offset += count;
        Ok(count)
    }
}

/// How one streamed read ended.
#[derive(Debug)]
enum ReadEnd {
    /// The whole answer was read; `truncated` is GitHub's flag.
    Complete {
        truncated: bool,
    },
    /// A limit stopped the read (entries, raw bytes): what was seen is a
    /// lower bound.
    Limit,
    Failed(GitHubClientError),
}

/// Parse one tree answer into `projection` as it streams. The parser runs on
/// a blocking thread fed with the body's chunks; at most
/// [`CHUNKS_IN_FLIGHT`] chunks wait between the two, so memory is the
/// projection plus one entry and a few chunks, whatever the answer's size.
async fn stream_tree(mut response: Response, projection: Projection) -> (Projection, ReadEnd) {
    let (sender, chunks) = mpsc::channel::<Vec<u8>>(CHUNKS_IN_FLIGHT);
    let parser = tokio::task::spawn_blocking(move || {
        let mut read = TreeRead::new(projection);
        let mut deserializer = serde_json::Deserializer::from_reader(ChunkReader::new(chunks));
        let parsed = TreeSeed(&mut read)
            .deserialize(&mut deserializer)
            .and_then(|()| deserializer.end())
            .is_ok();
        (read, parsed)
    });
    let mut streamed = 0_usize;
    let mut fed = None;
    loop {
        match response.chunk().await {
            Ok(Some(chunk)) => {
                streamed = streamed.saturating_add(chunk.len());
                if streamed > MAX_TREE_STREAM_BYTES {
                    fed = Some(ReadEnd::Limit);
                    break;
                }
                // The parser stopped early (a limit or a bad answer): its
                // result says which.
                if sender.send(chunk.to_vec()).await.is_err() {
                    break;
                }
            }
            Ok(None) => break,
            Err(error) => {
                fed = Some(ReadEnd::Failed(map_transport_error(error)));
                break;
            }
        }
    }
    drop(sender);
    let Ok((read, parsed)) = parser.await else {
        // The parser thread panicked; nothing of its state survives.
        return (
            Projection::Lookup {
                segment: String::new(),
                found: None,
            },
            ReadEnd::Failed(invalid_response()),
        );
    };
    let end = match (fed, read.stop, parsed, read.truncated) {
        (Some(end), _, _, _) => end,
        (None, Some(Stop::Limit), _, _) => ReadEnd::Limit,
        (None, Some(Stop::Invalid), _, _) | (None, None, false, _) | (None, None, true, None) => {
            ReadEnd::Failed(invalid_response())
        }
        (None, None, true, Some(_)) if !read.seen_tree => ReadEnd::Failed(invalid_response()),
        (None, None, true, Some(truncated)) => ReadEnd::Complete { truncated },
    };
    (read.projection, end)
}

/// The tree reads of one listing, counted against [`MAX_TREE_READS`].
pub(super) struct TreeReader<'a> {
    rest: &'a GitHubRest,
    owner: &'a str,
    repository: &'a str,
    reads: usize,
    deadline: tokio::time::Instant,
}

impl<'a> TreeReader<'a> {
    pub(super) fn new(rest: &'a GitHubRest, owner: &'a str, repository: &'a str) -> Self {
        Self {
            rest,
            owner,
            repository,
            reads: 0,
            deadline: Instant::now()
                .checked_add(MAX_LISTING_TIME)
                .unwrap_or_else(Instant::now)
                .into(),
        }
    }

    /// One tree read. Past [`MAX_TREE_READS`] or [`MAX_LISTING_TIME`] the
    /// listing ends as unreadable.
    async fn read(
        &mut self,
        tree_sha: &str,
        recursive: bool,
        projection: Projection,
    ) -> Result<(Projection, ReadEnd), GitHubListingError> {
        self.reads = self.reads.saturating_add(1);
        if self.reads > MAX_TREE_READS {
            return Err(GitHubListingError::TreeUnreadable);
        }
        let query = if recursive {
            vec![("recursive", "1".to_owned())]
        } else {
            Vec::new()
        };
        let path = [
            "repos",
            self.owner,
            self.repository,
            "git",
            "trees",
            tree_sha,
        ];
        let read = async {
            let response = self
                .rest
                .get_response(
                    GitHubRequestKind::Repository,
                    &path,
                    &query,
                    TREE_READ_TIMEOUT,
                )
                .await?;
            Ok::<_, GitHubClientError>(
                stream_tree(response.with_idle_timeout(TREE_READ_IDLE), projection).await,
            )
        };
        match tokio::time::timeout_at(self.deadline, read).await {
            Ok(result) => Ok(result?),
            Err(_) => Err(GitHubListingError::TreeUnreadable),
        }
    }

    /// The tree sha of `directory` (`a/b/c`) under `root`, one level read at
    /// a time.
    pub(super) async fn folder_sha(
        &mut self,
        root: String,
        directory: &str,
    ) -> Result<String, GitHubListingError> {
        let mut sha = root;
        for segment in directory.split('/') {
            let lookup = Projection::Lookup {
                segment: segment.to_owned(),
                found: None,
            };
            let (projection, end) = self.read(&sha, false, lookup).await?;
            let Projection::Lookup { found, .. } = projection else {
                return Err(invalid_response().into());
            };
            sha = match (found, end) {
                (Some(Lookup::Folder(next)), _) => next,
                (Some(Lookup::NotFolder), _) | (None, ReadEnd::Complete { truncated: false }) => {
                    return Err(GitHubListingError::DirectoryNotFound);
                }
                (Some(Lookup::Submodule), _) => return Err(GitHubListingError::Submodule),
                (None, ReadEnd::Failed(error)) => return Err(error.into()),
                // A cut answer may hold the folder further on: an ancestor
                // too large to search, not a missing folder.
                (None, ReadEnd::Complete { truncated: true } | ReadEnd::Limit) => {
                    return Err(GitHubListingError::PathUnreadable);
                }
            };
        }
        Ok(sha)
    }

    /// Every file of the tree `root`, whose paths are under `prefix` (`""`
    /// or a folder ending `/`). One recursive read; a read GitHub truncated
    /// is replaced by one level read and a recursive read of each
    /// sub-folder, as deep as it takes.
    pub(super) async fn files(
        &mut self,
        root: String,
        prefix: String,
    ) -> Result<FileListing, GitHubListingError> {
        let mut listing = FileListing::default();
        let mut pending = vec![(prefix, root)];
        while let Some((prefix, sha)) = pending.pop() {
            let mark = listing.mark();
            let recursive = Projection::Files {
                prefix: prefix.clone(),
                listing,
                folders: None,
            };
            let (projection, end) = self.read(&sha, true, recursive).await?;
            let Projection::Files { listing: read, .. } = projection else {
                return Err(invalid_response().into());
            };
            listing = read;
            let truncated = match end {
                ReadEnd::Complete { truncated } => truncated,
                ReadEnd::Failed(error) => return Err(error.into()),
                ReadEnd::Limit => true,
            };
            if listing.over() {
                // Over the limits: answer the files that fit. The count is
                // exact only when this read was whole and nothing is left
                // to read.
                listing.counted_all = !truncated && pending.is_empty();
                return Ok(listing);
            }
            if !truncated {
                continue;
            }
            // GitHub cut the answer: drop what it gave, read this folder one
            // level, and each sub-folder on its own.
            listing.rollback(mark);
            let level = Projection::Files {
                prefix,
                listing,
                folders: Some(Vec::new()),
            };
            let (projection, end) = self.read(&sha, false, level).await?;
            let Projection::Files {
                listing: read,
                folders,
                ..
            } = projection
            else {
                return Err(invalid_response().into());
            };
            listing = read;
            match end {
                ReadEnd::Complete { truncated: false } => {}
                ReadEnd::Failed(error) => return Err(error.into()),
                // Even one level is cut: the tree cannot be read whole.
                ReadEnd::Complete { truncated: true } | ReadEnd::Limit => {
                    return Err(GitHubListingError::TreeUnreadable);
                }
            }
            if listing.over() {
                return Ok(listing);
            }
            let folders = folders.unwrap_or_default();
            if self
                .reads
                .saturating_add(pending.len())
                .saturating_add(folders.len())
                > MAX_TREE_READS
            {
                // Too many folders to read one by one: what was counted so
                // far says nothing of the size, so no count is told.
                return Err(GitHubListingError::TreeUnreadable);
            }
            // Popped from the end: reversed, the folders list in order.
            pending.extend(folders.into_iter().rev());
        }
        Ok(listing)
    }
}

#[cfg(test)]
pub(in crate::toolkits) fn test_project_tree_files(
    value: &Value,
    prefix: &str,
) -> Result<(Value, bool), GitHubListingError> {
    let mut read = TreeRead::new(Projection::Files {
        prefix: prefix.to_owned(),
        listing: FileListing::default(),
        folders: None,
    });
    let bytes = serde_json::to_vec(value).map_err(|_| invalid_response())?;
    let mut deserializer = serde_json::Deserializer::from_slice(&bytes);
    let parsed = TreeSeed(&mut read).deserialize(&mut deserializer).is_ok();
    let truncated = read.truncated;
    let Projection::Files { mut listing, .. } = read.projection else {
        return Err(invalid_response().into());
    };
    if read.stop == Some(Stop::Limit) {
        return Err(GitHubListingError::TreeUnreadable);
    }
    let (true, Some(truncated), true) = (parsed, truncated, read.seen_tree) else {
        return Err(invalid_response().into());
    };
    listing.counted_all = !truncated;
    Ok((listing.into_value(prefix.trim_end_matches('/')), truncated))
}

/// The files counted, the paths kept and the room held for them after one
/// answer: past the limits the listing holds no more, whatever the answer's
/// size.
#[cfg(test)]
pub(in crate::toolkits) fn test_retained_paths(value: &Value) -> (usize, usize, usize) {
    let mut read = TreeRead::new(Projection::Files {
        prefix: String::new(),
        listing: FileListing::default(),
        folders: None,
    });
    let bytes = serde_json::to_vec(value).unwrap_or_default();
    let mut deserializer = serde_json::Deserializer::from_slice(&bytes);
    let _ = TreeSeed(&mut read).deserialize(&mut deserializer);
    match read.projection {
        Projection::Files { listing, .. } => {
            (listing.blobs, listing.files.len(), listing.files.capacity())
        }
        Projection::Lookup { .. } => (0, 0, 0),
    }
}
