//! The local history of Local work threads: `threads.sqlite` in the app data
//! directory (next to `workspaces.json` and the credentials file).
//!
//! A thread is a conversation a workspace session ran turns in. The server
//! keeps its messages; this store keeps what only the desktop saw: each
//! turn's `agent://event` stream (tool rows, approvals, statuses), the prompt
//! and its "@" mentions as typed, and the files the turn changed. Replaying a
//! turn is feeding its stored events through the webview's own turn reducer.
//!
//! Events are recorded HOST-side as they are emitted ([`TurnTap`]), so the
//! history survives a webview reload or crash. The emit path never touches
//! SQLite and never waits: [`TurnTap::emit`] only queues the event for the
//! writer (past [`CHANNEL_CAPACITY`] queued ops, the tap keeps it and merges
//! text until there is room; a turn's end hands whatever the tap still holds
//! over at once, in order), and a dedicated writer thread owns its own
//! connection. Reads and deletes wait for the writer (a flush), so an async
//! caller runs them off its runtime's workers ([`HistoryStore::read_thread`],
//! [`HistoryStore::forget_thread`]). It batches what arrives
//! into one transaction per flush: on every non-text event (so `done` and
//! `error` too), every [`FLUSH_INTERVAL`] or [`FLUSH_BYTES`], on a read or a
//! delete, at a turn's end and at the app's exit. Text is stored as APPENDED
//! chunks: the deltas of one batch are one row, numbered by the last delta
//! it holds; an earlier row is never rewritten. Replay folds the chunks the
//! way the reducer folds live deltas. A crash loses at most the last batch.
//!
//! Every row is keyed by the deployment origin, the signed-in user id, the
//! workspace id and the conversation id: another account or another
//! deployment never reads another's threads. Signing out keeps the rows (the
//! next sign-in of the same account sees them again); removing a workspace
//! deletes its rows for every account.
//!
//! Bounds: one event's strings are cut at [`MAX_EVENT_STRING`] bytes, a
//! turn's events at [`MAX_TURN_EVENT_BYTES`] (past it only `status`, `error`,
//! `usage_total` and `done` are kept, and the turn is marked
//! `events_truncated`), its
//! reasoning apart at [`MAX_TURN_THINKING_BYTES`] (past it, dropped), a turn's
//! stored diffs at [`MAX_DIFF_BYTES`] each and [`MAX_CHANGES_BYTES`] in all,
//! and a thread keeps its newest [`MAX_TURNS_PER_THREAD`] turns within
//! [`MAX_THREAD_BYTES`].
//!
//! Protection, on Unix: the directory is `0700`, the database is created
//! `0600` before SQLite opens it (SQLite gives its `-wal`/`-shm` files the
//! database's mode), it is opened without following a symlink, and a file
//! that is a symlink, not a regular file, another user's, or readable or
//! writable by group or others is refused (the app then runs without
//! history; a warning is logged). Contents are never logged.
//!
//! Schema (`PRAGMA user_version` = [`SCHEMA_VERSION`], WAL journal):
//!
//! ```sql
//! turns  (turn_id TEXT PRIMARY KEY, origin TEXT, user_id TEXT,
//!         workspace_id TEXT, conversation_id TEXT, conversation_uuid TEXT NULL,
//!         prompt TEXT, mentions TEXT /* JSON string[] */,
//!         started_at INTEGER /* Unix ms */, finished_at INTEGER NULL,
//!         changes TEXT NULL /* JSON FileChange[] */,
//!         events_bytes INTEGER, events_truncated INTEGER /* 0|1 */,
//!         turn_origin TEXT /* local | cloud (imported, ADR-0034) */,
//!         images TEXT /* JSON StoredImage[] (#1229): name, type, size, thumbnail */)
//! events (turn_id TEXT REFERENCES turns ON DELETE CASCADE, seq INTEGER,
//!         kind TEXT, payload TEXT /* JSON */, PRIMARY KEY (turn_id, seq))
//! resume_turns (workspace_id TEXT PRIMARY KEY, turn_id TEXT, origin TEXT,
//!         user_id TEXT, conversation_id TEXT /* JSON */,
//!         conversation_uuid TEXT NULL, project_id, application_id,
//!         version_id TEXT /* GUIDs */, mode TEXT /* build | plan | bypass | full_auto */,
//!         grant_json TEXT NULL, chain_root_execution_id TEXT NULL,
//!         continuation_index INTEGER, kind TEXT NULL, execution_id TEXT,
//!         last_committed_execution_id TEXT NULL, request TEXT NULL,
//!         brief TEXT NULL, last_check TEXT NULL /* JSON */,
//!         started_at, updated_at, deadline_at INTEGER /* Unix ms */,
//!         transcript TEXT NULL /* the goal check's turns, ≤ 32 KiB */)
//! take_back_threads (conversation_uuid TEXT PRIMARY KEY, origin TEXT,
//!         user_id TEXT, workspace_id TEXT, project_id TEXT /* GUID */,
//!         title TEXT NULL, created_at INTEGER /* Unix ms */,
//!         noticed TEXT NULL /* the last notice shown for it */,
//!         phase TEXT NULL /* reclaim_pending | reclaimed: the take-back began */)
//! thread_skill_pins (origin TEXT, user_id TEXT, workspace_id TEXT,
//!         conversation_id TEXT, project_id TEXT, skill_id TEXT /* GUIDs */,
//!         pinned_at INTEGER /* Unix ms */,
//!         PRIMARY KEY (origin, user_id, workspace_id, conversation_id, project_id, skill_id))
//! thread_settings (origin TEXT, user_id TEXT, workspace_id TEXT,
//!         conversation_id TEXT, respect_agents_md INTEGER /* 0|1 */,
//!         updated_at INTEGER /* Unix ms */,
//!         PRIMARY KEY (origin, user_id, workspace_id, conversation_id))
//! ```
//!
//! `thread_settings` (schema 7, issue 3130) holds a local thread's own
//! settings: whether its turns apply the folder's project instructions
//! (AGENTS.md, "Respect AGENTS.md"). A thread without a row reads as the
//! default (on). Keyed like the pins; a read takes the newest row of any
//! spelling of the thread.
//!
//! `thread_skill_pins` (schema 6, ADR-0050 amendment 1, A1.5; #2183) holds the
//! project skills pinned to a local thread: ids only, never text. The host
//! reads each at every turn, under the person's own token, and applies it
//! like a skill the message picked ([`ThreadSkillPin`]).
//!
//! `resume_turns` (schema 4, ADR-0045 decision 7) holds one record per
//! running turn: what the host needs to continue it after a restart
//! ([`ResumeRecord`]). A turn's start writes it, its commit updates it, and
//! the turn's normal end deletes it. Its writes go through the writer
//! thread like the events, so a turn never waits for them.
//!
//! `take_back_threads` (schema 5, ADR-0045 decision 8) holds one record per
//! thread sent to the cloud with **Take back when done** ([`TakeBackRecord`]):
//! the host takes it back when its cloud run completes, also after a
//! restart. A send writes it; the take-back (or the thread coming back any
//! other way) deletes it. Its writes are rare and synchronous.

use elitea_object_ids::{ApplicationId, ApplicationVersionId, ProjectId, SkillId, UserId};
use std::collections::{HashMap, HashSet, VecDeque};
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::mpsc::{Receiver, RecvTimeoutError, Sender};
use std::sync::{Arc, Mutex, RwLock};
use std::time::{Duration, Instant};

use rusqlite::{Connection, OpenFlags, params};
use serde::Serialize;
use serde_json::Value;

use crate::credentials_file::{create_private_dir, create_private_file};
use crate::d0::events::{AgentEvent, EventEmitter};
use crate::d0::recorder::FileChange;
use crate::error::HostError;

pub const FILE_NAME: &str = "threads.sqlite";
/// `PRAGMA user_version` of the schema this build writes.
pub const SCHEMA_VERSION: i64 = 9;
/// A string inside one event's payload is cut to this many bytes.
pub const MAX_EVENT_STRING: usize = 16 * 1024;
/// One turn's stored events, in payload bytes.
pub const MAX_TURN_EVENT_BYTES: usize = 4 * 1024 * 1024;
/// One turn's stored reasoning (`thinking_delta` text, #1228): a budget of
/// its own, outside [`MAX_TURN_EVENT_BYTES`], so a long-thinking model never
/// crowds the answer and the tool steps out. Past it further reasoning is
/// not stored (each block's `thinking_end` still is, with its length), and
/// the turn is not marked `events_truncated` for it.
pub const MAX_TURN_THINKING_BYTES: usize = 1024 * 1024;
/// One changed file's stored diff.
pub const MAX_DIFF_BYTES: usize = 64 * 1024;
/// All of one turn's stored diffs; later files keep their counts, not their diff.
pub const MAX_CHANGES_BYTES: usize = 1024 * 1024;
/// The newest turns a thread keeps.
pub const MAX_TURNS_PER_THREAD: usize = 200;
/// What a thread's turns may take in all (events and changes); the oldest
/// turns go first.
pub const MAX_THREAD_BYTES: i64 = 32 * 1024 * 1024;
/// The writer commits what is pending at least this often...
pub const FLUSH_INTERVAL: Duration = Duration::from_millis(500);
/// ...or once this many bytes of events are pending.
pub const FLUSH_BYTES: usize = 64 * 1024;
/// How long a writer with nothing pending may sit before it folds the WAL
/// into the database (`wal_checkpoint(TRUNCATE)`): the `-wal` file
/// otherwise keeps the turns' bytes on disk while the app sits open.
pub const WAL_IDLE_CHECKPOINT: Duration = Duration::from_secs(30);
/// Ops the writer's queue holds before a tap keeps them itself.
pub const CHANNEL_CAPACITY: usize = 1024;

const SCHEMA: &str = "
CREATE TABLE turns (
    turn_id TEXT PRIMARY KEY NOT NULL,
    origin TEXT NOT NULL,
    user_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL,
    conversation_uuid TEXT,
    prompt TEXT NOT NULL,
    mentions TEXT NOT NULL,
    started_at INTEGER NOT NULL,
    finished_at INTEGER,
    changes TEXT,
    events_bytes INTEGER NOT NULL DEFAULT 0,
    events_truncated INTEGER NOT NULL DEFAULT 0,
    turn_origin TEXT NOT NULL DEFAULT 'local',
    images TEXT NOT NULL DEFAULT '[]'
);
CREATE INDEX turns_by_thread
    ON turns (origin, user_id, workspace_id, conversation_id, started_at);
CREATE INDEX turns_by_workspace ON turns (workspace_id);
CREATE TABLE events (
    turn_id TEXT NOT NULL REFERENCES turns (turn_id) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    kind TEXT NOT NULL,
    payload TEXT NOT NULL,
    PRIMARY KEY (turn_id, seq)
) WITHOUT ROWID;
";

/// The resume records (schema 4): one per running turn, by workspace (a
/// workspace runs one turn at a time).
const RESUME_SCHEMA: &str = "
CREATE TABLE IF NOT EXISTS resume_turns (
    workspace_id TEXT PRIMARY KEY NOT NULL,
    turn_id TEXT NOT NULL,
    origin TEXT NOT NULL,
    user_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL,
    conversation_uuid TEXT,
    project_id TEXT NOT NULL,
    application_id TEXT NOT NULL,
    version_id TEXT NOT NULL,
    mode TEXT NOT NULL,
    grant_json TEXT,
    chain_root_execution_id TEXT,
    continuation_index INTEGER NOT NULL DEFAULT 0,
    kind TEXT,
    execution_id TEXT NOT NULL,
    last_committed_execution_id TEXT,
    request TEXT,
    brief TEXT,
    last_check TEXT,
    started_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    deadline_at INTEGER NOT NULL,
    transcript TEXT
);
";

/// The take-back records (schema 5): one per thread sent with "Take back
/// when done", by the conversation's UUID.
const TAKE_BACK_SCHEMA: &str = "
CREATE TABLE IF NOT EXISTS take_back_threads (
    conversation_uuid TEXT PRIMARY KEY NOT NULL,
    origin TEXT NOT NULL,
    user_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL,
    project_id TEXT NOT NULL,
    title TEXT,
    created_at INTEGER NOT NULL,
    noticed TEXT,
    phase TEXT
);
";

/// The project skills pinned to a local thread (schema 6). Keyed by the
/// conversation spelling the UI used (the id or the UUID): a read finds the
/// pins of every spelling the thread's stored turns know.
const THREAD_SKILL_PINS_SCHEMA: &str = "
CREATE TABLE IF NOT EXISTS thread_skill_pins (
    origin TEXT NOT NULL,
    user_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL,
    project_id TEXT NOT NULL,
    skill_id TEXT NOT NULL,
    pinned_at INTEGER NOT NULL,
    PRIMARY KEY (origin, user_id, workspace_id, conversation_id, project_id, skill_id)
);
";

/// A local thread's own settings (schema 7, issue 3130).
const THREAD_SETTINGS_SCHEMA: &str = "
CREATE TABLE IF NOT EXISTS thread_settings (
    origin TEXT NOT NULL,
    user_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL,
    respect_agents_md INTEGER NOT NULL DEFAULT 1,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (origin, user_id, workspace_id, conversation_id)
);
";

/// The tables of a store written before the ids were GUIDs (schema 8), dropped when it is
/// opened by this version. `events` goes first: it refers to `turns`.
const DROP_ALL: &str = "
DROP TABLE IF EXISTS events;
DROP TABLE IF EXISTS turns;
DROP TABLE IF EXISTS resume_turns;
DROP TABLE IF EXISTS take_back_threads;
DROP TABLE IF EXISTS thread_skill_pins;
DROP TABLE IF EXISTS thread_settings;
";

/// How a pin request ended.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PinOutcome {
    Pinned,
    /// The skill was pinned already (nothing changed).
    Already,
    /// The thread holds its most (nothing was pinned).
    Full,
}

/// One skill pinned to a thread: its project and its id.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ThreadSkillPin {
    pub project_id: ProjectId,
    pub skill_id: SkillId,
}

/// Reads the id (canonical GUID text) in column `index`.
fn id_at<T: std::str::FromStr>(row: &rusqlite::Row<'_>, index: usize) -> rusqlite::Result<T> {
    let text: String = row.get(index)?;
    text.parse().map_err(|_| {
        rusqlite::Error::FromSqlConversionFailure(
            index,
            rusqlite::types::Type::Text,
            "not a GUID".into(),
        )
    })
}

const TAKE_BACK_SELECT: &str = "SELECT conversation_uuid, origin, user_id, workspace_id,
    project_id, title, created_at, noticed, phase FROM take_back_threads";

fn take_back_row(row: &rusqlite::Row<'_>) -> rusqlite::Result<TakeBackRecord> {
    Ok(TakeBackRecord {
        conversation_uuid: row.get(0)?,
        owner: Owner {
            origin: row.get(1)?,
            user_id: id_at(row, 2)?,
        },
        workspace_id: row.get(3)?,
        project_id: id_at(row, 4)?,
        title: row.get(5)?,
        created_at: row.get(6)?,
        noticed: row.get(7)?,
        phase: row.get(8)?,
    })
}

/// A thread sent to the cloud with **Take back when done** (ADR-0045
/// decision 8): the host takes it back by itself when its cloud run
/// completes.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct TakeBackRecord {
    pub conversation_uuid: String,
    pub owner: Owner,
    pub workspace_id: String,
    pub project_id: ProjectId,
    /// The thread's name as the person saw it, for the notice.
    pub title: Option<String>,
    pub created_at: i64,
    /// The last notice shown for it (an outcome and its run), so one run
    /// is noticed once.
    pub noticed: Option<String>,
    /// How far the take-back got: `reclaim_pending` (asked while a cloud
    /// turn ran) or `reclaimed` (the thread is `RECLAIMING` for this
    /// desktop); `None` before. A later pass goes on from there, as the
    /// state then has no `last_cloud_run`.
    pub phase: Option<String>,
}

/// How a resume record's turn ran: the person's mode.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ResumeMode {
    Build,
    Plan,
    Bypass,
    /// Full auto (issue 3079): a resumed chain keeps it, while the policy
    /// allows it (the start checks again).
    FullAuto,
}

impl ResumeMode {
    /// The value the history record stores (a mode, not an error code).
    #[must_use]
    pub const fn stored(self) -> &'static str {
        match self {
            Self::Build => "build",
            Self::Plan => "plan",
            Self::Bypass => "bypass",
            Self::FullAuto => "full_auto",
        }
    }

    fn parse(text: &str) -> Self {
        match text {
            "plan" => Self::Plan,
            "bypass" => Self::Bypass,
            "full_auto" => Self::FullAuto,
            _ => Self::Build,
        }
    }
}

/// What the host keeps of a running turn to continue it after a restart
/// (ADR-0045 decision 7): the thread, the mode, the grant, the chain, the
/// run brief and the last goal check (decision 11), and the last committed
/// step. The agent's session (`sessions.sqlite`, by the conversation's
/// UUID) holds what the platform holds up to that step; a turn that never
/// committed is dropped from it when the session opens again.
#[derive(Clone, Debug, PartialEq)]
pub struct ResumeRecord {
    pub workspace_id: String,
    /// The running turn.
    pub turn_id: String,
    pub owner: Owner,
    /// The conversation's id as the UI sent it (a GUID).
    pub conversation_id: Value,
    pub conversation_uuid: Option<String>,
    pub project_id: ProjectId,
    pub application_id: ApplicationId,
    pub version_id: ApplicationVersionId,
    pub mode: ResumeMode,
    /// The unattended grant as the turn ran it (with its `grant_id` and
    /// `goal_check`); `None` for a turn the person attends.
    pub grant: Option<Value>,
    /// The chain's root execution; `None` without a grant.
    pub chain_root_execution_id: Option<String>,
    pub continuation_index: u32,
    /// The running turn's link kind (`step_limit`, `resume`, …); `None` on
    /// the chain's first turn.
    pub kind: Option<String>,
    /// The running turn's execution.
    pub execution_id: String,
    /// The last turn of the chain whose commit landed: the step the
    /// session holds.
    pub last_committed_execution_id: Option<String>,
    /// The person's request (the chain's first message, bounded), for a
    /// brief that was not ready yet.
    pub request: Option<String>,
    pub brief: Option<Value>,
    pub last_check: Option<Value>,
    /// Unix ms: the chain's (or the turn's) start, kept across the chain.
    pub started_at: i64,
    pub updated_at: i64,
    /// Unix ms: past it the record is dropped, not resumed.
    pub deadline_at: i64,
    /// The chain's goal-check transcript of its turns so far (newest kept,
    /// at most 32 KiB), so a check after the restart sees them too.
    pub transcript: Option<String>,
}

/// What a commit that continues the chain updates in its resume record:
/// the chain's goal state (JSON for the brief and the check).
#[derive(Clone, Debug, Default, PartialEq)]
pub struct ResumeProgress {
    pub brief: Option<Value>,
    pub last_check: Option<Value>,
    pub transcript: Option<String>,
}

/// A write to the resume records, in the writer's order.
enum ResumeWrite {
    Put(Box<ResumeRecord>),
    /// The running turn's commit landed and its chain goes on.
    Committed {
        workspace_id: String,
        turn_id: String,
        execution_id: String,
        brief: Option<String>,
        last_check: Option<String>,
        transcript: Option<String>,
    },
    /// The turn ended (only its own record goes).
    Delete {
        workspace_id: String,
        turn_id: String,
    },
}

/// Whose history a row is: the deployment and the signed-in user there.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Owner {
    /// The deployment origin, no trailing slash.
    pub origin: String,
    pub user_id: UserId,
}

/// An image a turn carried (#1229), as the history keeps it: never the
/// image, only its name, type, size and a JPEG thumbnail of at most 64 KiB
/// (`data:image/jpeg;base64,…`).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, serde::Deserialize)]
pub struct StoredImage {
    pub name: String,
    pub mime: String,
    pub bytes: usize,
    pub thumbnail: Option<String>,
}

/// A turn's row, written once its start succeeded.
#[derive(Clone, Debug)]
pub struct NewTurn {
    pub owner: Owner,
    pub workspace_id: String,
    pub conversation_id: String,
    pub conversation_uuid: Option<String>,
    pub turn_id: String,
    /// As the person typed it (the "@" list is `mentions`, not inlined).
    pub prompt: String,
    pub mentions: Vec<String>,
    /// The images the turn carried (#1229).
    pub images: Vec<StoredImage>,
    pub started_at: i64,
}

/// What [`HistoryStore::copy_thread`] did.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ThreadCopy {
    /// The number of turns copied (0 when the source has none here).
    Copied(usize),
    /// `up_to_turn` is not a turn of the source thread.
    UnknownTurn,
    /// The target thread already has turns: nothing was copied.
    TargetNotEmpty,
}

/// Where [`HistoryStore::copy_thread`] copies to: the new thread's id and
/// UUID, and the server fork's source-to-copy message UUID map.
#[derive(Clone, Copy, Debug)]
pub struct ThreadCopyTarget<'a> {
    pub id: &'a str,
    pub uuid: &'a str,
    pub messages: &'a HashMap<String, String>,
}

/// One stored event, in the `agent://event` shape.
#[derive(Clone, Debug, Serialize, PartialEq)]
pub struct StoredEvent {
    pub turn_id: String,
    pub seq: u64,
    pub kind: String,
    pub payload: Value,
}

/// One stored turn of a thread, as `thread_history` returns it.
#[derive(Clone, Debug, Serialize, PartialEq)]
pub struct StoredTurn {
    pub turn_id: String,
    pub conversation_id: String,
    pub conversation_uuid: Option<String>,
    pub prompt: String,
    pub mentions: Vec<String>,
    /// The images the turn carried: thumbnails only (#1229).
    pub images: Vec<StoredImage>,
    pub started_at: i64,
    pub finished_at: Option<i64>,
    pub events: Vec<StoredEvent>,
    /// The files the turn changed, as they were when it ended (`null`
    /// before it ended).
    pub changes: Option<Value>,
    pub events_truncated: bool,
    /// `done` (its `done` event is stored), `running` (this host is still
    /// running it) or `interrupted` (it never ended: the app quit or
    /// crashed). Set by the agent host, which knows what runs.
    pub state: &'static str,
    /// The host still keeps the turn: `turn_changes` and
    /// `checkpoint_restore` answer for it.
    pub live: bool,
    /// An `interrupted` turn the host can continue (a resume record holds
    /// it, ADR-0045 decision 7): the UI offers **Continue**
    /// (`agent_turn_resume`).
    pub resumable: bool,
    /// `local` (ran on this desktop) or `cloud` (imported from the cloud
    /// executor when the thread came back, ADR-0034 decision 8).
    pub origin: String,
}

/// A turn the cloud executor ran, as the desktop imports it.
#[derive(Clone, Debug, PartialEq)]
pub struct ImportedTurn {
    /// `cloud:<answer message uuid>`: importing twice adds nothing.
    pub turn_id: String,
    pub prompt: String,
    pub answer: String,
    pub is_error: bool,
    pub started_at: i64,
    pub finished_at: i64,
    /// The question's and the answer's message UUIDs.
    pub message_ids: Vec<String>,
    /// From the diff of the turn's cloud commit.
    pub changes: Vec<FileChange>,
}

fn storage(what: &str, error: &rusqlite::Error) -> HostError {
    HostError::Storage(format!("{what}: {error}"))
}

fn now_ms() -> i64 {
    chrono::Utc::now().timestamp_millis()
}

/// The threads idle past the retention cutoff `?1` (Unix ms): every turn
/// of the thread finished (a running turn, or one a crash left unfinished,
/// keeps its thread) and the last one finished before the cutoff. One query
/// for the Doctor's count and the repair's delete, so both see the same
/// threads.
const IDLE_THREADS: &str = "SELECT conversation_uuid FROM turns
    WHERE conversation_uuid IS NOT NULL
    GROUP BY conversation_uuid
    HAVING COUNT(*) = COUNT(finished_at) AND MAX(finished_at) < ?1";

/// The retention cutoff, in Unix ms: `idle_days` before now.
fn retention_cutoff_ms(idle_days: u32) -> i64 {
    let span = i64::try_from(
        u128::from(idle_days)
            .saturating_mul(86_400)
            .saturating_mul(1_000),
    )
    .unwrap_or(i64::MAX);
    now_ms().saturating_sub(span)
}

/// Cut `text` to at most `max` bytes on a character boundary, marking the cut.
fn cut(text: &str, max: usize) -> Option<String> {
    if text.len() <= max {
        return None;
    }
    let mut end = max;
    while !text.is_char_boundary(end) {
        end -= 1;
    }
    Some(format!("{}…", &text[..end]))
}

/// Every string in `value` cut to [`MAX_EVENT_STRING`] bytes.
fn bounded(mut value: Value) -> Value {
    fn walk(value: &mut Value) {
        match value {
            Value::String(text) => {
                if let Some(shorter) = cut(text, MAX_EVENT_STRING) {
                    *text = shorter;
                }
            }
            Value::Array(items) => items.iter_mut().for_each(walk),
            Value::Object(map) => map.values_mut().for_each(walk),
            _ => {}
        }
    }
    walk(&mut value);
    value
}

/// A turn's changed files as stored: diffs capped one by one and in all.
#[must_use]
pub fn stored_changes(changes: &[FileChange]) -> Value {
    let mut budget = MAX_CHANGES_BYTES;
    let files: Vec<Value> = changes
        .iter()
        .map(|change| {
            let mut diff = cut(&change.diff, MAX_DIFF_BYTES).unwrap_or_else(|| change.diff.clone());
            if diff.len() > budget {
                diff = String::new();
            }
            budget -= diff.len();
            let mut file = serde_json::json!({
                "path": change.path,
                "status": change.status,
                "added": change.added,
                "removed": change.removed,
                "diff": diff,
            });
            // What a binary or command-made row shows, as `turn_changes` has it.
            if change.binary {
                file["binary"] = Value::Bool(true);
            }
            if let Some(size) = change.size_before {
                file["size_before"] = Value::from(size);
            }
            if let Some(size) = change.size_after {
                file["size_after"] = Value::from(size);
            }
            if let Some(command) = &change.command {
                file["command"] = Value::String(
                    cut(command, MAX_EVENT_STRING).unwrap_or_else(|| command.clone()),
                );
            }
            file
        })
        .collect();
    Value::Array(files)
}

/// The refusals of the credentials file, for the database: an existing
/// file must be ours, regular and owner-only.
fn inspect(path: &Path) -> Result<(), HostError> {
    inspect_private(path, "the thread history")
}

/// [`inspect`] for any of the app's owner-only databases (`what` names it
/// in the log and the error: `sessions.sqlite` uses it too).
pub(crate) fn inspect_private(path: &Path, what: &str) -> Result<(), HostError> {
    let refuse = |why: &str| {
        log::warn!("refusing {what} {}: {why}", path.display());
        HostError::Storage(format!("{} {why}", path.display()))
    };
    let meta = match fs::symlink_metadata(path) {
        Ok(meta) => meta,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(()),
        Err(e) => return Err(HostError::Storage(e.to_string())),
    };
    if meta.file_type().is_symlink() {
        return Err(refuse("is a symbolic link"));
    }
    if !meta.is_file() {
        return Err(refuse("is not a regular file"));
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt as _;
        if meta.uid() != rustix::process::geteuid().as_raw() {
            return Err(refuse("belongs to another user"));
        }
        if meta.mode() & 0o077 != 0 {
            return Err(refuse("is readable or writable by other users"));
        }
    }
    Ok(())
}
/// One write for the history's writer thread.
enum Op {
    /// Boxed: a turn's row is the largest op by far.
    Begin(Box<NewTurn>),
    Event {
        turn_id: String,
        seq: u64,
        kind: &'static str,
        payload: String,
    },
    /// Text (or reasoning) deltas, merged: one appended row of `kind`
    /// (`text_delta` or `thinking_delta`), numbered by the last delta.
    Text {
        turn_id: String,
        seq: u64,
        kind: &'static str,
        text: String,
    },
    Truncated {
        turn_id: String,
    },
    Changes {
        turn_id: String,
        json: String,
    },
    /// The turn's `done` was recorded: mark it finished, trim its thread.
    Finish {
        turn_id: String,
        owner: Owner,
        workspace_id: String,
        conversation_id: String,
        conversation_uuid: Option<String>,
    },
    /// Remove the turns of every thread that sat idle past the cutoff
    /// (retention, [`IDLE_THREADS`]). The server keeps the messages; the
    /// turns' local recording goes. Answers with the number of threads.
    PruneIdle {
        cutoff_ms: i64,
        ack: std::sync::mpsc::Sender<rusqlite::Result<usize>>,
    },
    /// Commit what is pending, then answer.
    Flush(std::sync::mpsc::Sender<()>),
    /// A resume record's write (ADR-0045 decision 7).
    Resume(ResumeWrite),
}

impl Op {
    fn turn_id(&self) -> Option<&str> {
        match self {
            Self::Begin(turn) => Some(&turn.turn_id),
            Self::Event { turn_id, .. }
            | Self::Text { turn_id, .. }
            | Self::Truncated { turn_id }
            | Self::Changes { turn_id, .. }
            | Self::Finish { turn_id, .. } => Some(turn_id),
            Self::Flush(_) | Self::PruneIdle { .. } | Self::Resume(_) => None,
        }
    }

    /// `next` merged into this one when both are text of the same turn.
    fn absorb(&mut self, next: Op) -> Option<Op> {
        match (self, next) {
            (
                Self::Text {
                    turn_id,
                    seq,
                    kind,
                    text,
                },
                Self::Text {
                    turn_id: next_turn,
                    seq: next_seq,
                    kind: next_kind,
                    text: more,
                },
            ) if *turn_id == next_turn && *kind == next_kind => {
                text.push_str(&more);
                *seq = next_seq;
                None
            }
            (_, next) => Some(next),
        }
    }
}

fn open_connection(path: &Path) -> Result<Connection, HostError> {
    let conn =
        Connection::open_with_flags(path, OpenFlags::default() | OpenFlags::SQLITE_OPEN_NOFOLLOW)
            .map_err(|e| storage("could not open the thread history", &e))?;
    conn.busy_timeout(Duration::from_secs(5))
        .map_err(|e| storage("could not configure the thread history", &e))?;
    conn.pragma_update(None, "journal_mode", "WAL")
        .map_err(|e| storage("could not configure the thread history", &e))?;
    conn.pragma_update(None, "synchronous", "NORMAL")
        .map_err(|e| storage("could not configure the thread history", &e))?;
    conn.pragma_update(None, "foreign_keys", "ON")
        .map_err(|e| storage("could not configure the thread history", &e))?;
    Ok(conn)
}

/// What [`HistoryStore::try_send`] did with an op.
enum Sent {
    Queued,
    /// No room: the op, back.
    Full(Op),
    /// The writer is gone (the store is closing).
    Closed,
}

/// The writer's side of an open database: its queue and its thread.
struct Writing {
    sender: Sender<Op>,
    thread: std::thread::JoinHandle<()>,
}

pub struct HistoryStore {
    dir: PathBuf,
    path: PathBuf,
    /// Reads and deletes (the writer thread has its own connection);
    /// `None` while the store is closed (moved aside and not reopened).
    conn: Mutex<Option<Connection>>,
    /// The writer's queue (unbounded: a turn's end never waits for room;
    /// [`Self::queued`] is the bound the emit path keeps).
    sender: RwLock<Option<Sender<Op>>>,
    writer: Mutex<Option<std::thread::JoinHandle<()>>>,
    /// Ops queued and not yet taken by the writer.
    queued: Arc<AtomicUsize>,
    /// The writer's idle WAL checkpoint interval (reopens keep it).
    idle_checkpoint: Duration,
}

/// Open the database at `path` (created owner-only first) and start a
/// writer on it: the readers' connection and the writer. The idle interval
/// of the writer's WAL checkpoint, as named by the opening store.
fn start_at(
    path: &Path,
    queued: &Arc<AtomicUsize>,
    idle_checkpoint: Duration,
) -> Result<(Connection, Writing), HostError> {
    // Created owner-only BEFORE SQLite opens it, so it is never wider.
    match create_private_file(path) {
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => {}
        Err(e) => return Err(HostError::Storage(e.to_string())),
    }
    for sidecar in ["-wal", "-shm"] {
        inspect(&path.with_file_name(format!("{FILE_NAME}{sidecar}")))?;
    }
    let conn = open_connection(path)?;
    migrate(&conn)?;
    crate::sessions::ensure_incremental_vacuum(&conn, "the thread history");
    let writer_conn = open_connection(path)?;
    let (sender, receiver) = std::sync::mpsc::channel();
    queued.store(0, Ordering::SeqCst);
    let counter = queued.clone();
    let thread = std::thread::Builder::new()
        .name("history-writer".into())
        .spawn(move || Writer::new(writer_conn, counter).run(&receiver, idle_checkpoint))
        .map_err(|e| HostError::Storage(format!("could not start the history writer: {e}")))?;
    Ok((conn, Writing { sender, thread }))
}

impl HistoryStore {
    /// Open (or create) `threads.sqlite` in `dir`, and start its writer
    /// thread.
    ///
    /// # Errors
    ///
    /// The directory or file is refused (see the module docs), the file is
    /// not a database, or it was written by a newer schema.
    pub fn open(dir: &Path) -> Result<Self, HostError> {
        Self::open_at(dir, WAL_IDLE_CHECKPOINT)
    }

    /// [`Self::open`] with the interval of the idle WAL checkpoint named:
    /// tests run it short so the checkpoint does not wait the full
    /// [`WAL_IDLE_CHECKPOINT`].
    ///
    /// # Errors
    ///
    /// As [`Self::open`].
    pub fn open_at(dir: &Path, idle_checkpoint: Duration) -> Result<Self, HostError> {
        create_private_dir(dir)?;
        // Canonical, so the no-follow open below refuses a symlinked FILE,
        // not a symlink higher up (macOS's `/var` is one).
        let dir = fs::canonicalize(dir).map_err(|e| HostError::Storage(e.to_string()))?;
        let path = dir.join(FILE_NAME);
        inspect(&path)?;
        let queued = Arc::new(AtomicUsize::new(0));
        let (conn, writing) = start_at(&path, &queued, idle_checkpoint)?;
        Ok(Self {
            dir,
            path,
            conn: Mutex::new(Some(conn)),
            sender: RwLock::new(Some(writing.sender)),
            writer: Mutex::new(Some(writing.thread)),
            queued,
            idle_checkpoint,
        })
    }

    /// Stop the writer (it commits what it holds first) and close the
    /// readers' connection after a `wal_checkpoint(TRUNCATE)`; nothing is
    /// queued or read until the store is opened again. Holds `conn`.
    fn close(&self, conn: &mut Option<Connection>) {
        let sender = self
            .sender
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .take();
        drop(sender);
        let writer = self
            .writer
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .take();
        if let Some(writer) = writer
            && writer.join().is_err()
        {
            log::warn!("the thread history writer panicked");
        }
        if let Some(open) = conn.take() {
            // The WAL folded into the database, so the copy moved aside is
            // whole even without its sidecars; a damaged one may refuse.
            if let Err(error) = open.execute_batch("PRAGMA wal_checkpoint(TRUNCATE);") {
                log::warn!("the thread history could not be checkpointed before closing: {error}");
            }
            drop(open);
        }
    }

    /// The Doctor's repair: close the store, move `threads.sqlite` with its
    /// `-wal` and `-shm` (whichever exist) TOGETHER into a new directory
    /// `threads.sqlite.broken-<time>-<random>/` beside it, under their own
    /// names (so SQLite still pairs the database with its WAL there), then
    /// start a fresh, empty history. The directory it moved them to.
    ///
    /// # Errors
    ///
    /// The files could not be moved (the store is then reopened on them),
    /// or the fresh history could not be started (the store stays closed:
    /// the app runs without a history until it restarts).
    pub fn move_aside(&self) -> Result<PathBuf, HostError> {
        let mut conn = self
            .conn
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        self.close(&mut conn);
        let moved = move_files_aside(&self.dir, FILE_NAME, &history_files(&self.dir));
        let started = start_at(&self.path, &self.queued, self.idle_checkpoint);
        let (opened, writing) = match (&moved, started) {
            (_, Ok(started)) => started,
            (Err(_), Err(_)) => return moved,
            (Ok(aside), Err(error)) => {
                return Err(HostError::Storage(format!(
                    "moved to {}, but a new history could not start ({error}); restart {}",
                    aside.display(),
                    crate::brand::product()
                )));
            }
        };
        *conn = Some(opened);
        *self
            .sender
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(writing.sender);
        *self
            .writer
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(writing.thread);
        let aside = moved?;
        log::warn!(
            "diagnostics: moved the thread history aside to {}",
            aside.display()
        );
        Ok(aside)
    }

    /// Give the file's free space back to the OS (the Doctor's
    /// `history.vacuum`): deleted threads free pages the file would otherwise
    /// keep. Stop the writer and the reader, `VACUUM` the file, and start
    /// them again. The bytes the file held before.
    ///
    /// # Errors
    ///
    /// The file could not be vacuumed (the store is then reopened on it), or
    /// the reopened history could not start (it stays closed until restart).
    pub fn reclaim(&self) -> Result<u64, HostError> {
        let mut conn = self
            .conn
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        self.close(&mut conn);
        let before = crate::sessions::reclaim_database(&self.dir, FILE_NAME).map_err(|e| {
            log::warn!("the thread history could not be reclaimed: {e}");
            e
        });
        let started = start_at(&self.path, &self.queued, self.idle_checkpoint);
        let (opened, writing) = match (&before, started) {
            (_, Ok(started)) => started,
            (Err(_), Err(_)) => return before,
            (Ok(_), Err(error)) => {
                return Err(HostError::Storage(format!(
                    "a new history could not start after reclaim ({error}); restart {}",
                    crate::brand::product()
                )));
            }
        };
        *conn = Some(opened);
        *self
            .sender
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(writing.sender);
        *self
            .writer
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(writing.thread);
        let before = before?;
        log::warn!("diagnostics: reclaimed the thread history (it held {before} bytes)");
        Ok(before)
    }

    /// [`Self::thread`] on a blocking thread, for an async caller: the
    /// flush and the query never hold one of the runtime's workers.
    ///
    /// # Errors
    ///
    /// As [`Self::thread`].
    pub async fn read_thread(
        self: &Arc<Self>,
        owner: Owner,
        workspace_id: String,
        conversation: String,
    ) -> Result<Vec<StoredTurn>, HostError> {
        let store = self.clone();
        tokio::task::spawn_blocking(move || store.thread(&owner, &workspace_id, &conversation))
            .await
            .map_err(|e| HostError::Internal(format!("the history read stopped: {e}")))?
    }

    /// [`Self::delete_thread`] on a blocking thread, for an async caller.
    ///
    /// # Errors
    ///
    /// As [`Self::delete_thread`].
    pub async fn forget_thread(
        self: &Arc<Self>,
        owner: Owner,
        workspace_id: String,
        conversation: String,
    ) -> Result<usize, HostError> {
        let store = self.clone();
        tokio::task::spawn_blocking(move || {
            store.delete_thread(&owner, &workspace_id, &conversation)
        })
        .await
        .map_err(|e| HostError::Internal(format!("the history delete stopped: {e}")))?
    }

    #[must_use]
    pub fn path(&self) -> &Path {
        &self.path
    }

    fn with<T>(
        &self,
        what: &str,
        work: impl FnOnce(&mut Connection) -> rusqlite::Result<T>,
    ) -> Result<T, HostError> {
        let mut conn = self
            .conn
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let Some(conn) = conn.as_mut() else {
            return Err(HostError::Storage(format!(
                "{what}: the thread history is closed; restart {}",
                crate::brand::product()
            )));
        };
        work(conn).map_err(|e| storage(what, &e))
    }

    /// Queue `op` without waiting; handed back when [`CHANNEL_CAPACITY`]
    /// ops are already queued.
    fn try_send(&self, op: Op) -> Sent {
        if self.queued.load(Ordering::SeqCst) >= CHANNEL_CAPACITY {
            return Sent::Full(op);
        }
        if self.send(op) {
            Sent::Queued
        } else {
            Sent::Closed
        }
    }

    /// Queue `op` whatever is queued already (a turn's end, a flush): the
    /// queue is unbounded, so this never waits either.
    fn send(&self, op: Op) -> bool {
        let sender = self
            .sender
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let Some(sender) = sender.as_ref() else {
            return false;
        };
        self.queued.fetch_add(1, Ordering::SeqCst);
        if sender.send(op).is_ok() {
            true
        } else {
            self.queued.fetch_sub(1, Ordering::SeqCst);
            false
        }
    }

    /// Commit everything queued so far and wait for it (a read, a delete,
    /// the app's exit). Blocks: never on an async worker.
    pub fn flush(&self) {
        let (ack, done) = std::sync::mpsc::channel();
        if self.send(Op::Flush(ack)) && done.recv_timeout(Duration::from_secs(5)).is_err() {
            log::warn!("the thread history writer did not answer a flush in time");
        }
    }

    /// The turns of one thread of `owner`, oldest first, with their events.
    /// `conversation` matches the id the turns were started with or the
    /// conversation's UUID. `state` and `live` are left for the caller
    /// (`interrupted` / `false` unless a `done` was stored).
    ///
    /// # Errors
    ///
    /// The database could not be read.
    pub fn thread(
        &self,
        owner: &Owner,
        workspace_id: &str,
        conversation: &str,
    ) -> Result<Vec<StoredTurn>, HostError> {
        // A running turn's events so far, not just what the last batch wrote.
        self.flush();
        self.with("could not read the thread history", |conn| {
            let uuid = thread_uuid(conn, owner, workspace_id, conversation)?;
            let mut turns: Vec<StoredTurn> = {
                let mut statement = conn.prepare(&format!(
                    "SELECT turn_id, conversation_id, conversation_uuid, prompt, mentions,
                            started_at, finished_at, changes, events_truncated, turn_origin,
                            images
                     FROM turns
                     WHERE {THREAD}
                     ORDER BY started_at, rowid"
                ))?;
                statement
                    .query_map(
                        params![
                            owner.origin,
                            owner.user_id.to_string(),
                            workspace_id,
                            conversation,
                            uuid
                        ],
                        |row| {
                            let mentions: String = row.get(4)?;
                            let changes: Option<String> = row.get(7)?;
                            let images: String = row.get(10)?;
                            Ok(StoredTurn {
                                images: serde_json::from_str(&images).unwrap_or_default(),
                                turn_id: row.get(0)?,
                                conversation_id: row.get(1)?,
                                conversation_uuid: row.get(2)?,
                                prompt: row.get(3)?,
                                mentions: serde_json::from_str(&mentions).unwrap_or_default(),
                                started_at: row.get(5)?,
                                finished_at: row.get(6)?,
                                events: Vec::new(),
                                changes: changes.and_then(|c| serde_json::from_str(&c).ok()),
                                events_truncated: row.get::<_, i64>(8)? != 0,
                                state: "interrupted",
                                live: false,
                                resumable: false,
                                origin: row.get(9)?,
                            })
                        },
                    )?
                    .collect::<rusqlite::Result<_>>()?
            };
            let mut statement = conn
                .prepare("SELECT seq, kind, payload FROM events WHERE turn_id = ?1 ORDER BY seq")?;
            for turn in &mut turns {
                turn.events = statement
                    .query_map(params![turn.turn_id], |row| {
                        let seq: i64 = row.get(0)?;
                        let payload: String = row.get(2)?;
                        Ok(StoredEvent {
                            turn_id: turn.turn_id.clone(),
                            seq: u64::try_from(seq).unwrap_or_default(),
                            kind: row.get(1)?,
                            payload: serde_json::from_str(&payload).unwrap_or(Value::Null),
                        })
                    })?
                    .collect::<rusqlite::Result<_>>()?;
                if turn.events.iter().any(|event| event.kind == "done") {
                    turn.state = "done";
                }
            }
            let mut statement = conn.prepare(
                "SELECT 1 FROM resume_turns WHERE turn_id = ?1 AND origin = ?2 AND user_id = ?3",
            )?;
            for turn in &mut turns {
                turn.resumable = turn.state == "interrupted"
                    && statement.exists(params![
                        turn.turn_id,
                        owner.origin,
                        owner.user_id.to_string()
                    ])?;
            }
            Ok(turns)
        })
    }

    /// Add turns the cloud executor ran (ADR-0034 decision 8) to a thread,
    /// with `turn_origin = 'cloud'`, each as the events a live turn would
    /// have stored (`status` running, the answer as one `text_delta`,
    /// `status` done or error, `done`). A turn already imported (same id)
    /// is left as it is; the number added.
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn import_turns(
        &self,
        owner: &Owner,
        workspace_id: &str,
        conversation_uuid: &str,
        turns: &[ImportedTurn],
    ) -> Result<usize, HostError> {
        self.flush();
        self.with("could not import the cloud turns", |conn| {
            let tx = conn.transaction()?;
            let mut added = 0;
            for turn in turns {
                let inserted = tx.execute(
                    "INSERT OR IGNORE INTO turns (turn_id, origin, user_id, workspace_id,
                         conversation_id, conversation_uuid, prompt, mentions, started_at,
                         finished_at, changes, turn_origin)
                     VALUES (?1, ?2, ?3, ?4, ?5, ?5, ?6, '[]', ?7, ?8, ?9, 'cloud')",
                    params![
                        turn.turn_id,
                        owner.origin,
                        owner.user_id.to_string(),
                        workspace_id,
                        conversation_uuid,
                        cut(&turn.prompt, MAX_EVENT_STRING).unwrap_or_else(|| turn.prompt.clone()),
                        turn.started_at,
                        turn.finished_at,
                        stored_changes(&turn.changes).to_string(),
                    ],
                )?;
                if inserted == 0 {
                    continue;
                }
                added += 1;
                let phase = if turn.is_error { "error" } else { "done" };
                let events = [
                    (
                        "status",
                        serde_json::json!({"phase": "running", "message": "cloud executor"}),
                    ),
                    ("text_delta", serde_json::json!({"text": turn.answer})),
                    ("status", serde_json::json!({"phase": phase})),
                    (
                        "done",
                        serde_json::json!({
                            "committed": true,
                            "conversation_id": conversation_uuid,
                            "message_ids": turn.message_ids,
                            "changed_files": turn.changes.len(),
                        }),
                    ),
                ];
                for (seq, (kind, payload)) in events.into_iter().enumerate() {
                    insert_event(
                        &tx,
                        &turn.turn_id,
                        seq as u64,
                        kind,
                        &bounded(payload).to_string(),
                    )?;
                }
            }
            prune_thread(
                &tx,
                owner,
                workspace_id,
                conversation_uuid,
                Some(conversation_uuid),
            )?;
            tx.commit()?;
            Ok(added)
        })
    }

    /// The conversation UUIDs one thread of `owner` is known by (its turns'
    /// own, and `conversation` when it is one): what the agent's session
    /// memory is keyed by.
    ///
    /// # Errors
    ///
    /// The database could not be read.
    pub fn thread_uuids(
        &self,
        owner: &Owner,
        workspace_id: &str,
        conversation: &str,
    ) -> Result<Vec<String>, HostError> {
        self.flush();
        self.with("could not read the thread history", |conn| {
            let uuid = thread_uuid(conn, owner, workspace_id, conversation)?;
            let mut statement = conn.prepare(&format!(
                "SELECT DISTINCT conversation_uuid FROM turns
                 WHERE {THREAD} AND conversation_uuid IS NOT NULL"
            ))?;
            let mut uuids: Vec<String> = statement
                .query_map(
                    params![
                        owner.origin,
                        owner.user_id.to_string(),
                        workspace_id,
                        conversation,
                        uuid
                    ],
                    |row| row.get(0),
                )?
                .collect::<rusqlite::Result<_>>()?;
            uuids.push(uuid);
            uuids.sort();
            uuids.dedup();
            Ok(uuids)
        })
    }

    /// Every thread a workspace has turns in, whoever's: deployment, user
    /// and conversation UUID.
    ///
    /// # Errors
    ///
    /// The database could not be read.
    pub fn workspace_threads(
        &self,
        workspace_id: &str,
    ) -> Result<Vec<(String, UserId, String)>, HostError> {
        self.flush();
        self.with("could not read the workspace's history", |conn| {
            let mut statement = conn.prepare(
                "SELECT DISTINCT origin, user_id, conversation_uuid FROM turns
                 WHERE workspace_id = ?1 AND conversation_uuid IS NOT NULL",
            )?;
            statement
                .query_map(params![workspace_id], |row| {
                    Ok((row.get(0)?, id_at(row, 1)?, row.get(2)?))
                })?
                .collect()
        })
    }

    /// Forget one thread of `owner`; the number of turns deleted.
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn delete_thread(
        &self,
        owner: &Owner,
        workspace_id: &str,
        conversation: &str,
    ) -> Result<usize, HostError> {
        self.flush();
        self.with("could not delete the thread history", |conn| {
            let uuid = thread_uuid(conn, owner, workspace_id, conversation)?;
            delete_pins(conn, owner, workspace_id, conversation, &uuid)?;
            conn.execute(
                &format!("DELETE FROM turns WHERE {THREAD}"),
                params![
                    owner.origin,
                    owner.user_id.to_string(),
                    workspace_id,
                    conversation,
                    uuid
                ],
            )
        })
    }

    /// The number of threads idle more than `idle_days` ([`IDLE_THREADS`]):
    /// what [`Self::prune_idle`] would forget. The Doctor's retention check
    /// counts these before it offers `threads.prune`.
    ///
    /// # Errors
    ///
    /// The database could not be read.
    pub fn idle_threads(&self, idle_days: u32) -> Result<usize, HostError> {
        let cutoff_ms = retention_cutoff_ms(idle_days);
        self.with("could not read the thread history", |conn| {
            conn.query_row(
                &format!("SELECT COUNT(*) FROM ({IDLE_THREADS})"),
                params![cutoff_ms],
                |row| row.get(0),
            )
        })
    }

    /// Remove every thread idle more than `idle_days` ([`IDLE_THREADS`]):
    /// all its turns finished, the last before the cutoff. A thread with a
    /// turn still running (or never finished) is kept. Answers with the
    /// number of threads forgotten. The server keeps the messages; what only
    /// this device recorded (the tool rows, approvals and file changes of
    /// those turns) is gone for good, which is why the Doctor runs it only on
    /// the person's confirm. Queued on the writer (after the queued turns),
    /// so it sees the app's last turns.
    ///
    /// # Errors
    ///
    /// The writer stopped (the store is closed).
    pub fn prune_idle(&self, idle_days: u32) -> Result<usize, HostError> {
        // The prune goes through the writer, after everything queued so
        // far: the app's in-flight turns are settled first, and the prune
        // sees a quiet table. The cutoff, not the rows, travels the queue
        // (durable messages carry bounded metadata, never data).
        let cutoff_ms = retention_cutoff_ms(idle_days);
        let (ack, done) = std::sync::mpsc::channel();
        if !self.send(Op::PruneIdle { cutoff_ms, ack }) {
            return Err(HostError::Storage(
                "the thread history stopped before it could prune".into(),
            ));
        }
        let pruned = done
            .recv_timeout(Duration::from_secs(30))
            .map_err(|_| HostError::Storage("the thread history writer did not prune".into()))?;
        self.flush();
        pruned.map_err(|e| HostError::Storage(format!("the thread history could not prune: {e}")))
    }

    /// Copy one thread of `owner` into a new, empty thread of the same
    /// workspace (a fork, `thread_history_fork`): the source's turns, oldest
    /// first, up to and including `up_to_turn` (all of them when `None`),
    /// less those in `skip` (a turn still running), each under a new turn
    /// id and keyed by the target's id and UUID, with every event. A
    /// copied `done` event names the copies' messages: each of its
    /// `message_ids` found in the target's `messages` (the server fork's source-to-copy
    /// map, `forked_messages`) is rewritten, so a fork of the fork can name a
    /// copied turn's answer. One transaction: the target gets all of the
    /// turns or none. The source is not changed. Only `owner`'s rows are
    /// read, so another account's or deployment's thread copies nothing.
    ///
    /// # Errors
    ///
    /// The database could not be read or written.
    pub fn copy_thread(
        &self,
        owner: &Owner,
        workspace_id: &str,
        source: &str,
        target: ThreadCopyTarget<'_>,
        up_to_turn: Option<&str>,
        skip: &HashSet<String>,
    ) -> Result<ThreadCopy, HostError> {
        let ThreadCopyTarget {
            id: target_id,
            uuid: target_uuid,
            messages,
        } = target;
        self.flush();
        self.with("could not copy the thread history", |conn| {
            let tx = conn.transaction()?;
            let source_uuid = thread_uuid(&tx, owner, workspace_id, source)?;
            let target_known = thread_uuid(&tx, owner, workspace_id, target_id)?;
            let occupied: i64 = tx.query_row(
                &format!("SELECT count(*) FROM turns WHERE {THREAD}"),
                params![
                    owner.origin,
                    owner.user_id.to_string(),
                    workspace_id,
                    target_uuid,
                    target_known
                ],
                |row| row.get(0),
            )?;
            if occupied > 0 {
                return Ok(ThreadCopy::TargetNotEmpty);
            }
            let ids: Vec<String> = {
                let mut statement = tx.prepare(&format!(
                    "SELECT turn_id FROM turns WHERE {THREAD} ORDER BY started_at, rowid"
                ))?;
                statement
                    .query_map(
                        params![
                            owner.origin,
                            owner.user_id.to_string(),
                            workspace_id,
                            source,
                            source_uuid
                        ],
                        |row| row.get(0),
                    )?
                    .collect::<rusqlite::Result<_>>()?
            };
            let ids: Vec<String> = match up_to_turn {
                None => ids,
                Some(last) => match ids.iter().position(|id| id == last) {
                    Some(index) => ids[..=index].to_vec(),
                    None => return Ok(ThreadCopy::UnknownTurn),
                },
            };
            let mut copied = 0;
            for old in ids.iter().filter(|id| !skip.contains(*id)) {
                let new = uuid::Uuid::new_v4().to_string();
                tx.execute(
                    "INSERT INTO turns (turn_id, origin, user_id, workspace_id, conversation_id,
                         conversation_uuid, prompt, mentions, started_at, finished_at, changes,
                         events_bytes, events_truncated, turn_origin, images)
                     SELECT ?1, origin, user_id, workspace_id, ?2, ?3, prompt, mentions,
                            started_at, finished_at, changes, events_bytes, events_truncated,
                            turn_origin, images
                     FROM turns WHERE turn_id = ?4",
                    params![new, target_id, target_uuid, old],
                )?;
                tx.execute(
                    "INSERT INTO events (turn_id, seq, kind, payload)
                     SELECT ?1, seq, kind, payload FROM events WHERE turn_id = ?2",
                    params![new, old],
                )?;
                if !messages.is_empty() {
                    rename_done_messages(&tx, &new, messages)?;
                }
                copied += 1;
            }
            // The fork keeps applying the skills the source had pinned (same
            // projects, same order), in the same transaction as its turns.
            let source_spellings = spellings(&tx, owner, workspace_id, source)?;
            for held in read_pins(&tx, owner, workspace_id, &source_spellings)? {
                tx.execute(
                    "INSERT INTO thread_skill_pins (origin, user_id, workspace_id, conversation_id,
                         project_id, skill_id, pinned_at)
                     SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7
                     WHERE NOT EXISTS (SELECT 1 FROM thread_skill_pins
                         WHERE origin = ?1 AND user_id = ?2 AND workspace_id = ?3
                         AND conversation_id = ?4 AND project_id = ?5 AND skill_id = ?6)",
                    params![
                        owner.origin,
                        owner.user_id.to_string(),
                        workspace_id,
                        target_id,
                        held.project_id.to_string(),
                        held.skill_id.to_string(),
                        now_ms()
                    ],
                )?;
            }
            // And its Respect AGENTS.md choice (issue 3130), when it has one.
            if !read_respect_agents_md(&tx, owner, workspace_id, &source_spellings)? {
                write_respect_agents_md(&tx, owner, workspace_id, target_id, false)?;
            }
            prune_thread(&tx, owner, workspace_id, target_id, Some(target_uuid))?;
            tx.commit()?;
            Ok(ThreadCopy::Copied(copied))
        })
    }

    /// Forget every thread of a removed workspace, whoever's.
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn delete_workspace(&self, workspace_id: &str) -> Result<usize, HostError> {
        self.flush();
        self.with("could not delete the workspace's history", |conn| {
            conn.execute(
                "DELETE FROM resume_turns WHERE workspace_id = ?1",
                params![workspace_id],
            )?;
            conn.execute(
                "DELETE FROM thread_skill_pins WHERE workspace_id = ?1",
                params![workspace_id],
            )?;
            conn.execute(
                "DELETE FROM thread_settings WHERE workspace_id = ?1",
                params![workspace_id],
            )?;
            conn.execute(
                "DELETE FROM turns WHERE workspace_id = ?1",
                params![workspace_id],
            )
        })
    }

    /// Keep `record` as its workspace's resume record (a turn started): it
    /// replaces the record of the workspace's previous turn. A turn of the
    /// same chain keeps the chain's start, deadline and last committed
    /// step.
    pub fn resume_put(&self, record: ResumeRecord) {
        self.send(Op::Resume(ResumeWrite::Put(Box::new(record))));
    }

    /// The record's turn committed and its chain goes on: the last
    /// committed step, the brief, the last goal check and the transcript.
    pub fn resume_committed(
        &self,
        workspace_id: &str,
        turn_id: &str,
        execution_id: &str,
        progress: ResumeProgress,
    ) {
        self.send(Op::Resume(ResumeWrite::Committed {
            workspace_id: workspace_id.to_owned(),
            turn_id: turn_id.to_owned(),
            execution_id: execution_id.to_owned(),
            brief: progress.brief.as_ref().map(Value::to_string),
            last_check: progress.last_check.as_ref().map(Value::to_string),
            transcript: progress.transcript,
        }));
    }

    /// The turn ended: its record goes (a later turn's record stays).
    pub fn resume_delete(&self, workspace_id: &str, turn_id: &str) {
        self.send(Op::Resume(ResumeWrite::Delete {
            workspace_id: workspace_id.to_owned(),
            turn_id: turn_id.to_owned(),
        }));
    }

    /// Every resume record, after what is queued was written. Blocks.
    ///
    /// # Errors
    ///
    /// The database could not be read.
    pub fn resume_records(&self) -> Result<Vec<ResumeRecord>, HostError> {
        self.flush();
        self.with("could not read the resume records", |conn| {
            let mut statement = conn.prepare(
                "SELECT workspace_id, turn_id, origin, user_id, conversation_id,
                        conversation_uuid, project_id, application_id, version_id, mode,
                        grant_json, chain_root_execution_id, continuation_index, kind,
                        execution_id, last_committed_execution_id, request, brief,
                        last_check, started_at, updated_at, deadline_at, transcript
                 FROM resume_turns ORDER BY started_at",
            )?;
            let json = |text: Option<String>| text.and_then(|t| serde_json::from_str(&t).ok());
            statement
                .query_map([], |row| {
                    let conversation: String = row.get(4)?;
                    let mode: String = row.get(9)?;
                    Ok(ResumeRecord {
                        workspace_id: row.get(0)?,
                        turn_id: row.get(1)?,
                        owner: Owner {
                            origin: row.get(2)?,
                            user_id: id_at(row, 3)?,
                        },
                        conversation_id: serde_json::from_str(&conversation)
                            .unwrap_or(Value::String(conversation)),
                        conversation_uuid: row.get(5)?,
                        project_id: id_at(row, 6)?,
                        application_id: id_at(row, 7)?,
                        version_id: id_at(row, 8)?,
                        mode: ResumeMode::parse(&mode),
                        grant: json(row.get(10)?),
                        chain_root_execution_id: row.get(11)?,
                        continuation_index: u32::try_from(row.get::<_, i64>(12)?)
                            .unwrap_or_default(),
                        kind: row.get(13)?,
                        execution_id: row.get(14)?,
                        last_committed_execution_id: row.get(15)?,
                        request: row.get(16)?,
                        brief: json(row.get(17)?),
                        last_check: json(row.get(18)?),
                        started_at: row.get(19)?,
                        updated_at: row.get(20)?,
                        deadline_at: row.get(21)?,
                        transcript: row.get(22)?,
                    })
                })?
                .collect()
        })
    }

    /// [`Self::resume_records`] on a blocking thread, for an async caller.
    ///
    /// # Errors
    ///
    /// As [`Self::resume_records`].
    pub async fn read_resume_records(self: &Arc<Self>) -> Result<Vec<ResumeRecord>, HostError> {
        let store = self.clone();
        tokio::task::spawn_blocking(move || store.resume_records())
            .await
            .map_err(|e| HostError::Internal(format!("the resume read stopped: {e}")))?
    }

    /// Keep `record`: its thread is taken back when its cloud run completes
    /// (ADR-0045 decision 8). Replaces the thread's earlier record.
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn take_back_put(&self, record: &TakeBackRecord) -> Result<(), HostError> {
        self.with("could not keep the take-back record", |conn| {
            conn.execute(
                "INSERT INTO take_back_threads (conversation_uuid, origin, user_id,
                     workspace_id, project_id, title, created_at, noticed, phase)
                 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)
                 ON CONFLICT (conversation_uuid) DO UPDATE SET
                     origin = excluded.origin, user_id = excluded.user_id,
                     workspace_id = excluded.workspace_id,
                     project_id = excluded.project_id, title = excluded.title,
                     created_at = excluded.created_at, noticed = excluded.noticed,
                     phase = excluded.phase",
                params![
                    record.conversation_uuid,
                    record.owner.origin,
                    record.owner.user_id.to_string(),
                    record.workspace_id,
                    record.project_id.to_string(),
                    record.title,
                    record.created_at,
                    record.noticed,
                    record.phase,
                ],
            )
            .map(|_| ())
        })
    }

    /// `owner`'s take-back records, oldest first.
    ///
    /// # Errors
    ///
    /// The database could not be read.
    pub fn take_back_records(&self, owner: &Owner) -> Result<Vec<TakeBackRecord>, HostError> {
        self.with("could not read the take-back records", |conn| {
            let mut statement = conn.prepare(&format!(
                "{TAKE_BACK_SELECT} WHERE origin = ?1 AND user_id = ?2 ORDER BY created_at"
            ))?;
            statement
                .query_map(
                    params![owner.origin, owner.user_id.to_string()],
                    take_back_row,
                )?
                .collect()
        })
    }

    /// The thread's take-back record, whoever's it is.
    ///
    /// # Errors
    ///
    /// The database could not be read.
    pub fn take_back_of(
        &self,
        conversation_uuid: &str,
    ) -> Result<Option<TakeBackRecord>, HostError> {
        self.with("could not read the take-back record", |conn| {
            let mut statement =
                conn.prepare(&format!("{TAKE_BACK_SELECT} WHERE conversation_uuid = ?1"))?;
            statement
                .query_map(params![conversation_uuid], take_back_row)?
                .next()
                .transpose()
        })
    }

    /// The notice shown for the thread's record (`key`: an outcome and its
    /// run), so the same run is not noticed again.
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn take_back_noticed(&self, conversation_uuid: &str, key: &str) -> Result<(), HostError> {
        self.with("could not update the take-back record", |conn| {
            conn.execute(
                "UPDATE take_back_threads SET noticed = ?2 WHERE conversation_uuid = ?1",
                params![conversation_uuid, key],
            )
            .map(|_| ())
        })
    }

    /// How far the thread's take-back got ([`TakeBackRecord::phase`]).
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn take_back_phase(
        &self,
        conversation_uuid: &str,
        phase: Option<&str>,
    ) -> Result<(), HostError> {
        self.with("could not update the take-back record", |conn| {
            conn.execute(
                "UPDATE take_back_threads SET phase = ?2 WHERE conversation_uuid = ?1",
                params![conversation_uuid, phase],
            )
            .map(|_| ())
        })
    }

    /// The project skills pinned to the thread, oldest first.
    ///
    /// # Errors
    ///
    /// The database could not be read.
    pub fn thread_skill_pins(
        &self,
        owner: &Owner,
        workspace_id: &str,
        conversation: &str,
    ) -> Result<Vec<ThreadSkillPin>, HostError> {
        self.flush();
        self.with("could not read the thread's pinned skills", |conn| {
            let spellings = spellings(conn, owner, workspace_id, conversation)?;
            read_pins(conn, owner, workspace_id, &spellings)
        })
    }

    /// [`Self::thread_skill_pins`] on a blocking thread, for an async caller.
    ///
    /// # Errors
    ///
    /// As [`Self::thread_skill_pins`].
    pub async fn read_thread_skill_pins(
        self: &Arc<Self>,
        owner: Owner,
        workspace_id: String,
        conversation: String,
    ) -> Result<Vec<ThreadSkillPin>, HostError> {
        let store = self.clone();
        tokio::task::spawn_blocking(move || {
            store.thread_skill_pins(&owner, &workspace_id, &conversation)
        })
        .await
        .map_err(|e| HostError::Internal(format!("the pin read stopped: {e}")))?
    }

    /// Pin a project skill to the thread, unless it holds `limit` already.
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn thread_skill_pin(
        &self,
        owner: &Owner,
        workspace_id: &str,
        conversation: &str,
        pin: ThreadSkillPin,
        limit: usize,
    ) -> Result<PinOutcome, HostError> {
        self.flush();
        self.with("could not pin the skill", |conn| {
            let tx = conn.transaction()?;
            let spellings = spellings(&tx, owner, workspace_id, conversation)?;
            // A skill id is the project's: another project's skill of the same
            // id is another pin, and counts for its own project's bound only.
            let held: Vec<ThreadSkillPin> = read_pins(&tx, owner, workspace_id, &spellings)?
                .into_iter()
                .filter(|have| have.project_id == pin.project_id)
                .collect();
            if held.iter().any(|have| have.skill_id == pin.skill_id) {
                return Ok(PinOutcome::Already);
            }
            if held.len() >= limit {
                return Ok(PinOutcome::Full);
            }
            tx.execute(
                "INSERT INTO thread_skill_pins (origin, user_id, workspace_id, conversation_id,
                     project_id, skill_id, pinned_at)
                 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)",
                params![
                    owner.origin,
                    owner.user_id.to_string(),
                    workspace_id,
                    conversation,
                    pin.project_id.to_string(),
                    pin.skill_id.to_string(),
                    now_ms()
                ],
            )?;
            tx.commit()?;
            Ok(PinOutcome::Pinned)
        })
    }

    /// Unpin a skill from the thread (every spelling of it); whether it was
    /// pinned.
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn thread_skill_unpin(
        &self,
        owner: &Owner,
        workspace_id: &str,
        conversation: &str,
        skill_id: SkillId,
    ) -> Result<bool, HostError> {
        self.flush();
        self.with("could not unpin the skill", |conn| {
            let spellings = spellings(conn, owner, workspace_id, conversation)?;
            let mut removed = 0;
            for spelling in &spellings {
                removed += conn.execute(
                    "DELETE FROM thread_skill_pins WHERE origin = ?1 AND user_id = ?2
                     AND workspace_id = ?3 AND conversation_id = ?4 AND skill_id = ?5",
                    params![
                        owner.origin,
                        owner.user_id.to_string(),
                        workspace_id,
                        spelling,
                        skill_id.to_string()
                    ],
                )?;
            }
            Ok(removed > 0)
        })
    }

    /// Whether the thread's turns apply the folder's project instructions
    /// (issue 3130, "Respect AGENTS.md"): on unless the person turned it off.
    ///
    /// # Errors
    ///
    /// The database could not be read.
    pub fn thread_respects_agents_md(
        &self,
        owner: &Owner,
        workspace_id: &str,
        conversation: &str,
    ) -> Result<bool, HostError> {
        self.flush();
        self.with("could not read the thread's settings", |conn| {
            let spellings = spellings(conn, owner, workspace_id, conversation)?;
            read_respect_agents_md(conn, owner, workspace_id, &spellings)
        })
    }

    /// [`Self::thread_respects_agents_md`] on a blocking thread.
    ///
    /// # Errors
    ///
    /// As [`Self::thread_respects_agents_md`].
    pub async fn read_thread_respects_agents_md(
        self: &Arc<Self>,
        owner: Owner,
        workspace_id: String,
        conversation: String,
    ) -> Result<bool, HostError> {
        let store = self.clone();
        tokio::task::spawn_blocking(move || {
            store.thread_respects_agents_md(&owner, &workspace_id, &conversation)
        })
        .await
        .map_err(|e| HostError::Internal(format!("the settings read stopped: {e}")))?
    }

    /// Keep the thread's Respect AGENTS.md choice: every spelling the
    /// thread is known by reads it from now on (the next turn's start).
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn set_thread_respects_agents_md(
        &self,
        owner: &Owner,
        workspace_id: &str,
        conversation: &str,
        respect: bool,
    ) -> Result<(), HostError> {
        self.flush();
        self.with("could not keep the thread's settings", |conn| {
            let tx = conn.transaction()?;
            for spelling in spellings(&tx, owner, workspace_id, conversation)? {
                write_respect_agents_md(&tx, owner, workspace_id, &spelling, respect)?;
            }
            tx.commit()
        })
    }

    /// The thread is back (or will not be taken back by itself): its record
    /// goes.
    ///
    /// # Errors
    ///
    /// The database could not be written.
    pub fn take_back_delete(&self, conversation_uuid: &str) -> Result<(), HostError> {
        self.with("could not delete the take-back record", |conn| {
            conn.execute(
                "DELETE FROM take_back_threads WHERE conversation_uuid = ?1",
                params![conversation_uuid],
            )
            .map(|_| ())
        })
    }
}

impl Drop for HistoryStore {
    /// The writer commits what is left and stops once its queue closes.
    fn drop(&mut self) {
        drop(
            self.sender
                .get_mut()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .take(),
        );
        if let Some(writer) = self
            .writer
            .get_mut()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .take()
            && writer.join().is_err()
        {
            log::warn!("the thread history writer panicked");
        }
    }
}

/// The database and its sidecars, as they sit in `dir`.
pub fn history_files(dir: &Path) -> Vec<PathBuf> {
    ["", "-wal", "-shm"]
        .iter()
        .map(|suffix| dir.join(format!("{FILE_NAME}{suffix}")))
        .collect()
}

/// Move whichever of `files` exist (the entries themselves: a symlink is
/// moved, never followed) into a new directory beside them,
/// `<name>.broken-<time>-<random>/`, keeping their names; never over an
/// earlier copy. The new directory.
///
/// # Errors
///
/// The directory could not be made, or a file could not be moved (those
/// moved before it stay in the directory).
pub fn move_files_aside(
    parent: &Path,
    name: &str,
    files: &[PathBuf],
) -> Result<PathBuf, HostError> {
    let aside = unique_aside_dir(parent, name)?;
    for file in files {
        if fs::symlink_metadata(file).is_err() {
            continue;
        }
        let target = aside.join(file.file_name().unwrap_or_default());
        fs::rename(file, &target).map_err(|e| {
            HostError::Storage(format!("could not move {} aside: {e}", file.display()))
        })?;
    }
    Ok(aside)
}

/// A new, owner-only directory `<name>.broken-<YYYYmmdd-HHMMSS-mmm>-<rand>`
/// in `parent`: created exclusively, so it is never an earlier one.
///
/// # Errors
///
/// It could not be created.
pub fn unique_aside_dir(parent: &Path, name: &str) -> Result<PathBuf, HostError> {
    let mut last = None;
    for _ in 0..16 {
        let stamp = chrono::Utc::now().format("%Y%m%d-%H%M%S-%3f");
        let random: u32 = rand::random();
        let dir = parent.join(format!("{name}.broken-{stamp}-{random:08x}"));
        let mut builder = fs::DirBuilder::new();
        {
            use elitea_local_tools::sys::os::DirBuilderExt as _;
            builder.mode(0o700);
        }
        match builder.create(&dir) {
            Ok(()) => return Ok(dir),
            Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => last = Some(e),
            Err(e) => {
                return Err(HostError::Storage(format!(
                    "could not make a folder to move {name} aside into: {e}"
                )));
            }
        }
    }
    Err(HostError::Storage(format!(
        "could not make a folder to move {name} aside into: {}",
        last.map(|e| e.to_string()).unwrap_or_default()
    )))
}

/// The writer thread: owns its connection, batches ops into one
/// transaction per flush (see the module docs).
struct Writer {
    conn: Connection,
    /// The store's count of queued ops: one less per op taken.
    queued: Arc<AtomicUsize>,
    pending: Vec<Op>,
    pending_bytes: usize,
    since: Option<Instant>,
    /// Turns a write failed for: their later ops are dropped.
    failed: HashSet<String>,
    /// Committed batches: every 64th, the file gives its free pages back to
    /// the OS (incremental vacuum, [`crate::sessions::ensure_incremental_vacuum`]).
    commits: u64,
    /// Something was written (a commit, a flush before a delete, a prune)
    /// since the last idle checkpoint: an idle writer with nothing new
    /// sleeps instead of checkpointing every interval.
    dirty: bool,
}

impl Writer {
    fn new(conn: Connection, queued: Arc<AtomicUsize>) -> Self {
        Self {
            conn,
            queued,
            pending: Vec::new(),
            pending_bytes: 0,
            since: None,
            failed: HashSet::new(),
            commits: 0,
            dirty: false,
        }
    }

    fn run(mut self, receiver: &Receiver<Op>, idle_checkpoint: Duration) {
        loop {
            let next = match self.since {
                None => {
                    // Nothing pending: wait for an op, and fold the WAL into
                    // the database when the queue has sat idle a while (the
                    // `-wal` file otherwise keeps the turns' bytes on disk).
                    match receiver.recv_timeout(idle_checkpoint) {
                        Ok(op) => Ok(op),
                        Err(RecvTimeoutError::Timeout) => {
                            if self.dirty {
                                self.checkpoint_wal();
                                self.dirty = false;
                            }
                            Err(RecvTimeoutError::Timeout)
                        }
                        Err(RecvTimeoutError::Disconnected) => Err(RecvTimeoutError::Disconnected),
                    }
                }
                Some(since) => {
                    // Something pending: the flush timer already wakes the
                    // writer on its own.
                    receiver.recv_timeout(FLUSH_INTERVAL.saturating_sub(since.elapsed()))
                }
            };
            if next.is_ok() {
                self.queued.fetch_sub(1, Ordering::SeqCst);
            }
            match next {
                Ok(Op::Flush(ack)) => {
                    self.commit();
                    // A flush precedes the readers' deletes, which write
                    // through the other connection.
                    self.dirty = true;
                    let _ = ack.send(());
                }
                Ok(Op::PruneIdle { cutoff_ms, ack }) => {
                    // Retention: settle the queued turns first (commit),
                    // then prune in its own transaction and answer the
                    // caller.
                    self.commit();
                    let pruned = prune_idle_threads(&self.conn, cutoff_ms);
                    self.dirty = true;
                    // A prune frees whole threads: give the pages back now.
                    if let Err(error) = self.conn.pragma_update(None, "incremental_vacuum", 0) {
                        log::warn!("the thread history could not vacuum: {error}");
                    }
                    let _ = ack.send(pruned);
                }
                Ok(op) => self.push(op),
                Err(RecvTimeoutError::Timeout) => self.commit(),
                Err(RecvTimeoutError::Disconnected) => {
                    self.commit();
                    return;
                }
            }
        }
    }

    fn push(&mut self, op: Op) {
        let text = matches!(op, Op::Text { .. });
        self.pending_bytes += match &op {
            Op::Text { text, .. } => text.len(),
            Op::Event { payload, .. } => payload.len(),
            _ => 0,
        };
        self.since.get_or_insert_with(Instant::now);
        let op = match self.pending.last_mut() {
            Some(last) => last.absorb(op),
            None => Some(op),
        };
        if let Some(op) = op {
            self.pending.push(op);
        }
        // A non-text event ends a text run (and `done` ends the turn).
        if !text || self.pending_bytes >= FLUSH_BYTES {
            self.commit();
        }
    }

    fn commit(&mut self) {
        self.since = None;
        self.pending_bytes = 0;
        if self.pending.is_empty() {
            return;
        }
        let ops = std::mem::take(&mut self.pending);
        let tx = match self.conn.transaction() {
            Ok(tx) => tx,
            Err(error) => {
                log::warn!("the thread history could not write: {error}");
                return;
            }
        };
        for op in ops {
            if let Op::Resume(write) = op {
                if let Err(error) = apply_resume(&tx, write) {
                    log::warn!("the thread history could not keep a resume record: {error}");
                }
                continue;
            }
            let Some(turn_id) = op.turn_id().map(str::to_owned) else {
                continue;
            };
            if self.failed.contains(&turn_id) {
                continue;
            }
            if let Err(error) = apply(&tx, op) {
                log::warn!("the thread history stopped recording a turn: {error}");
                self.failed.insert(turn_id);
            }
        }
        if let Err(error) = tx.commit() {
            log::warn!("the thread history could not commit: {error}");
        }
        self.commits += 1;
        self.dirty = true;
        // The pages a delete or a thread trim freed would otherwise stay in
        // the file's free space, and the file would only grow.
        if self.commits.is_multiple_of(64)
            && let Err(error) = self.conn.pragma_update(None, "incremental_vacuum", 0)
        {
            log::warn!("the thread history could not vacuum: {error}");
        }
    }

    /// Fold the WAL into the database, truncating the `-wal` file; log a
    /// warning when it could not.
    fn checkpoint_wal(&self) {
        if let Err(error) = self.conn.execute_batch("PRAGMA wal_checkpoint(TRUNCATE);") {
            log::warn!("the thread history could not be checkpointed: {error}");
        }
    }
}

fn add_bytes(conn: &Connection, turn_id: &str, bytes: usize) -> rusqlite::Result<usize> {
    conn.execute(
        "UPDATE turns SET events_bytes = events_bytes + ?2 WHERE turn_id = ?1",
        params![turn_id, i64::try_from(bytes).unwrap_or(i64::MAX)],
    )
}

/// Remove the threads idle past `cutoff_ms` ([`IDLE_THREADS`]), across
/// every account and workspace (retention has no owner). A thread is its
/// turns, there is no thread table; the turns' events go with them (`ON
/// DELETE CASCADE`). One transaction, so the count is what was deleted.
/// Answers with the number of threads forgotten.
fn prune_idle_threads(conn: &Connection, cutoff_ms: i64) -> rusqlite::Result<usize> {
    let tx = conn.unchecked_transaction()?;
    let threads: usize = tx.query_row(
        &format!("SELECT COUNT(*) FROM ({IDLE_THREADS})"),
        params![cutoff_ms],
        |row| row.get(0),
    )?;
    tx.execute(
        &format!("DELETE FROM turns WHERE conversation_uuid IN ({IDLE_THREADS})"),
        params![cutoff_ms],
    )?;
    tx.commit()?;
    Ok(threads)
}

/// Rewrite the `message_ids` of the `done` events of `turn_id` through
/// `messages`; an id it does not name is kept.
fn rename_done_messages(
    conn: &Connection,
    turn_id: &str,
    messages: &HashMap<String, String>,
) -> rusqlite::Result<()> {
    let done: Vec<(i64, String)> = {
        let mut statement =
            conn.prepare("SELECT seq, payload FROM events WHERE turn_id = ?1 AND kind = 'done'")?;
        statement
            .query_map(params![turn_id], |row| Ok((row.get(0)?, row.get(1)?)))?
            .collect::<rusqlite::Result<_>>()?
    };
    for (seq, payload) in done {
        let Ok(mut value) = serde_json::from_str::<Value>(&payload) else {
            continue;
        };
        let Some(ids) = value.get_mut("message_ids").and_then(Value::as_array_mut) else {
            continue;
        };
        let mut changed = false;
        for id in ids.iter_mut() {
            if let Some(copy) = id.as_str().and_then(|old| messages.get(old)) {
                *id = Value::String(copy.clone());
                changed = true;
            }
        }
        if changed {
            conn.execute(
                "UPDATE events SET payload = ?3 WHERE turn_id = ?1 AND seq = ?2",
                params![turn_id, seq, value.to_string()],
            )?;
        }
    }
    Ok(())
}

fn insert_event(
    conn: &Connection,
    turn_id: &str,
    seq: u64,
    kind: &str,
    payload: &str,
) -> rusqlite::Result<()> {
    conn.execute(
        "INSERT OR REPLACE INTO events (turn_id, seq, kind, payload) VALUES (?1, ?2, ?3, ?4)",
        params![
            turn_id,
            i64::try_from(seq).unwrap_or(i64::MAX),
            kind,
            payload
        ],
    )?;
    add_bytes(conn, turn_id, payload.len()).map(|_| ())
}

/// One op against the writer's transaction. Text is only ever INSERTed
/// (an appended chunk), never an UPDATE of earlier text.
/// Whether the record in the table and the one written are of one chain.
const SAME_CHAIN: &str = "resume_turns.chain_root_execution_id = excluded.chain_root_execution_id";

fn apply_resume(conn: &Connection, write: ResumeWrite) -> rusqlite::Result<()> {
    match write {
        ResumeWrite::Put(record) => {
            let text = |value: Option<&Value>| value.map(Value::to_string);
            conn.execute(
                &format!(
                    "INSERT INTO resume_turns (workspace_id, turn_id, origin, user_id,
                         conversation_id, conversation_uuid, project_id, application_id,
                         version_id, mode, grant_json, chain_root_execution_id,
                         continuation_index, kind, execution_id,
                         last_committed_execution_id, request, brief, last_check,
                         started_at, updated_at, deadline_at, transcript)
                     VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14,
                         ?15, ?16, ?17, ?18, ?19, ?20, ?21, ?22, ?23)
                     ON CONFLICT (workspace_id) DO UPDATE SET
                         turn_id = excluded.turn_id, origin = excluded.origin,
                         user_id = excluded.user_id,
                         conversation_id = excluded.conversation_id,
                         conversation_uuid = excluded.conversation_uuid,
                         project_id = excluded.project_id,
                         application_id = excluded.application_id,
                         version_id = excluded.version_id, mode = excluded.mode,
                         grant_json = excluded.grant_json,
                         chain_root_execution_id = excluded.chain_root_execution_id,
                         continuation_index = excluded.continuation_index,
                         kind = excluded.kind, execution_id = excluded.execution_id,
                         last_committed_execution_id = COALESCE(
                             excluded.last_committed_execution_id,
                             CASE WHEN {SAME_CHAIN}
                             THEN resume_turns.last_committed_execution_id END),
                         request = excluded.request, brief = excluded.brief,
                         last_check = excluded.last_check,
                         transcript = excluded.transcript,
                         started_at = CASE WHEN {SAME_CHAIN}
                             THEN resume_turns.started_at ELSE excluded.started_at END,
                         updated_at = excluded.updated_at,
                         deadline_at = CASE WHEN {SAME_CHAIN}
                             THEN resume_turns.deadline_at ELSE excluded.deadline_at END"
                ),
                params![
                    record.workspace_id,
                    record.turn_id,
                    record.owner.origin,
                    record.owner.user_id.to_string(),
                    record.conversation_id.to_string(),
                    record.conversation_uuid,
                    record.project_id.to_string(),
                    record.application_id.to_string(),
                    record.version_id.to_string(),
                    record.mode.stored(),
                    text(record.grant.as_ref()),
                    record.chain_root_execution_id,
                    record.continuation_index,
                    record.kind,
                    record.execution_id,
                    record.last_committed_execution_id,
                    record.request,
                    text(record.brief.as_ref()),
                    text(record.last_check.as_ref()),
                    record.started_at,
                    record.updated_at,
                    record.deadline_at,
                    record.transcript,
                ],
            )
            .map(|_| ())
        }
        ResumeWrite::Committed {
            workspace_id,
            turn_id,
            execution_id,
            brief,
            last_check,
            transcript,
        } => conn
            .execute(
                "UPDATE resume_turns SET last_committed_execution_id = ?3,
                     brief = COALESCE(?4, brief), last_check = COALESCE(?5, last_check),
                     transcript = COALESCE(?7, transcript), updated_at = ?6
                 WHERE workspace_id = ?1 AND turn_id = ?2",
                params![
                    workspace_id,
                    turn_id,
                    execution_id,
                    brief,
                    last_check,
                    now_ms(),
                    transcript
                ],
            )
            .map(|_| ()),
        ResumeWrite::Delete {
            workspace_id,
            turn_id,
        } => conn
            .execute(
                "DELETE FROM resume_turns WHERE workspace_id = ?1 AND turn_id = ?2",
                params![workspace_id, turn_id],
            )
            .map(|_| ()),
    }
}

fn apply(conn: &Connection, op: Op) -> rusqlite::Result<()> {
    match op {
        // Intercepted on the queue before `apply` (it answers its caller in
        // its own transaction), so it never reaches a write here.
        Op::PruneIdle { .. } => Ok(()),
        Op::Begin(turn) => {
            let mentions = serde_json::to_string(&turn.mentions).unwrap_or_else(|_| "[]".into());
            let images = serde_json::to_string(&turn.images).unwrap_or_else(|_| "[]".into());
            conn.execute(
                "INSERT INTO turns (turn_id, origin, user_id, workspace_id, conversation_id,
                     conversation_uuid, prompt, mentions, started_at, images)
                 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10)",
                params![
                    turn.turn_id,
                    turn.owner.origin,
                    turn.owner.user_id.to_string(),
                    turn.workspace_id,
                    turn.conversation_id,
                    turn.conversation_uuid,
                    turn.prompt,
                    mentions,
                    turn.started_at,
                    images,
                ],
            )
            .map(|_| ())
        }
        Op::Event {
            turn_id,
            seq,
            kind,
            payload,
        } => insert_event(conn, &turn_id, seq, kind, &payload),
        Op::Text {
            turn_id,
            seq,
            kind,
            text,
        } => {
            let payload = serde_json::json!({ "text": text }).to_string();
            insert_event(conn, &turn_id, seq, kind, &payload)
        }
        Op::Truncated { turn_id } => conn
            .execute(
                "UPDATE turns SET events_truncated = 1 WHERE turn_id = ?1",
                params![turn_id],
            )
            .map(|_| ()),
        Op::Changes { turn_id, json } => conn
            .execute(
                "UPDATE turns SET changes = ?2 WHERE turn_id = ?1",
                params![turn_id, json],
            )
            .map(|_| ()),
        Op::Finish {
            turn_id,
            owner,
            workspace_id,
            conversation_id,
            conversation_uuid,
        } => {
            conn.execute(
                "UPDATE turns SET finished_at = ?2 WHERE turn_id = ?1",
                params![turn_id, now_ms()],
            )?;
            prune_thread(
                conn,
                &owner,
                &workspace_id,
                &conversation_id,
                conversation_uuid.as_deref(),
            )
            .map(|_| ())
        }
        Op::Flush(_) | Op::Resume(_) => Ok(()),
    }
}

/// One thread of one owner's workspace, for either spelling of its
/// conversation: `?1` origin, `?2` user, `?3` workspace, `?4` the id or
/// UUID asked for, `?5` the UUID it is known by ([`thread_uuid`]). A
/// thread whose turns started under both spellings is one thread.
const THREAD: &str = "origin = ?1 AND user_id = ?2 AND workspace_id = ?3
    AND (conversation_id IN (?4, ?5) OR conversation_uuid IN (?4, ?5))";

/// Every spelling the thread is known by: `conversation`, its UUID, and the
/// ids and UUIDs of its stored turns.
fn spellings(
    conn: &Connection,
    owner: &Owner,
    workspace_id: &str,
    conversation: &str,
) -> rusqlite::Result<Vec<String>> {
    let uuid = thread_uuid(conn, owner, workspace_id, conversation)?;
    let mut all = vec![conversation.to_owned(), uuid.clone()];
    let mut statement = conn.prepare(&format!(
        "SELECT DISTINCT conversation_id, conversation_uuid FROM turns WHERE {THREAD}"
    ))?;
    let rows = statement.query_map(
        params![
            owner.origin,
            owner.user_id.to_string(),
            workspace_id,
            conversation,
            uuid
        ],
        |row| Ok((row.get::<_, String>(0)?, row.get::<_, Option<String>>(1)?)),
    )?;
    for row in rows {
        let (id, known) = row?;
        all.push(id);
        all.extend(known);
    }
    all.sort();
    all.dedup();
    Ok(all)
}

/// The pins under any of `spellings`, oldest first.
fn read_pins(
    conn: &Connection,
    owner: &Owner,
    workspace_id: &str,
    spellings: &[String],
) -> rusqlite::Result<Vec<ThreadSkillPin>> {
    let mut statement = conn.prepare(
        "SELECT project_id, skill_id FROM thread_skill_pins
         WHERE origin = ?1 AND user_id = ?2 AND workspace_id = ?3 AND conversation_id = ?4
         ORDER BY pinned_at, rowid",
    )?;
    let mut pins: Vec<ThreadSkillPin> = Vec::new();
    for spelling in spellings {
        let rows = statement.query_map(
            params![
                owner.origin,
                owner.user_id.to_string(),
                workspace_id,
                spelling
            ],
            |row| {
                Ok(ThreadSkillPin {
                    project_id: id_at(row, 0)?,
                    skill_id: id_at(row, 1)?,
                })
            },
        )?;
        for row in rows {
            pins.push(row?);
        }
    }
    let mut seen = HashSet::new();
    Ok(pins
        .into_iter()
        .filter(|pin| seen.insert((pin.project_id, pin.skill_id)))
        .collect())
}

/// Forget the thread's pins under every spelling it is known by.
fn delete_pins(
    conn: &Connection,
    owner: &Owner,
    workspace_id: &str,
    conversation: &str,
    uuid: &str,
) -> rusqlite::Result<()> {
    let mut all = spellings(conn, owner, workspace_id, conversation)?;
    all.push(uuid.to_owned());
    for spelling in all {
        conn.execute(
            "DELETE FROM thread_skill_pins WHERE origin = ?1 AND user_id = ?2
             AND workspace_id = ?3 AND conversation_id = ?4",
            params![
                owner.origin,
                owner.user_id.to_string(),
                workspace_id,
                spelling
            ],
        )?;
        conn.execute(
            "DELETE FROM thread_settings WHERE origin = ?1 AND user_id = ?2
             AND workspace_id = ?3 AND conversation_id = ?4",
            params![
                owner.origin,
                owner.user_id.to_string(),
                workspace_id,
                spelling
            ],
        )?;
    }
    Ok(())
}

/// Keep `respect` as the thread's Respect AGENTS.md choice under
/// `conversation` (the spelling the UI used).
fn write_respect_agents_md(
    conn: &Connection,
    owner: &Owner,
    workspace_id: &str,
    conversation: &str,
    respect: bool,
) -> rusqlite::Result<()> {
    conn.execute(
        "INSERT INTO thread_settings (origin, user_id, workspace_id, conversation_id,
             respect_agents_md, updated_at)
         VALUES (?1, ?2, ?3, ?4, ?5, ?6)
         ON CONFLICT (origin, user_id, workspace_id, conversation_id)
         DO UPDATE SET respect_agents_md = excluded.respect_agents_md,
                       updated_at = excluded.updated_at",
        params![
            owner.origin,
            owner.user_id.to_string(),
            workspace_id,
            conversation,
            i64::from(respect),
            now_ms()
        ],
    )?;
    Ok(())
}

/// Whether the thread known by any of `spellings` respects AGENTS.md: its
/// newest settings row, or on (the default) without one.
fn read_respect_agents_md(
    conn: &Connection,
    owner: &Owner,
    workspace_id: &str,
    spellings: &[String],
) -> rusqlite::Result<bool> {
    use rusqlite::OptionalExtension as _;
    let mut statement = conn.prepare(
        "SELECT respect_agents_md, updated_at FROM thread_settings
         WHERE origin = ?1 AND user_id = ?2 AND workspace_id = ?3 AND conversation_id = ?4",
    )?;
    let mut newest: Option<(i64, bool)> = None;
    for spelling in spellings {
        let row: Option<(bool, i64)> = statement
            .query_row(
                params![
                    owner.origin,
                    owner.user_id.to_string(),
                    workspace_id,
                    spelling
                ],
                |row| Ok((row.get::<_, i64>(0)? != 0, row.get(1)?)),
            )
            .optional()?;
        if let Some((respect, at)) = row
            && newest.is_none_or(|(seen, _)| at >= seen)
        {
            newest = Some((at, respect));
        }
    }
    Ok(newest.is_none_or(|(_, respect)| respect))
}

/// The UUID the stored turns know `conversation` by (itself when none
/// does, or when it is the UUID).
fn thread_uuid(
    conn: &Connection,
    owner: &Owner,
    workspace_id: &str,
    conversation: &str,
) -> rusqlite::Result<String> {
    use rusqlite::OptionalExtension as _;
    let uuid: Option<String> = conn
        .query_row(
            "SELECT conversation_uuid FROM turns
             WHERE origin = ?1 AND user_id = ?2 AND workspace_id = ?3
               AND conversation_id = ?4 AND conversation_uuid IS NOT NULL
             ORDER BY started_at DESC LIMIT 1",
            params![
                owner.origin,
                owner.user_id.to_string(),
                workspace_id,
                conversation
            ],
            |row| row.get(0),
        )
        .optional()?;
    Ok(uuid.unwrap_or_else(|| conversation.to_owned()))
}

/// Keep a thread within its bounds: the newest turns, up to
/// [`MAX_TURNS_PER_THREAD`] and [`MAX_THREAD_BYTES`]. The thread is what
/// [`HistoryStore::thread`] reads for either spelling of the conversation
/// (the id a turn started with, or its UUID): a thread whose turns started
/// under both is pruned as one.
fn prune_thread(
    conn: &Connection,
    owner: &Owner,
    workspace_id: &str,
    conversation_id: &str,
    conversation_uuid: Option<&str>,
) -> rusqlite::Result<usize> {
    let uuid = match conversation_uuid {
        Some(uuid) => uuid.to_owned(),
        None => thread_uuid(conn, owner, workspace_id, conversation_id)?,
    };
    let sizes: Vec<(String, i64)> = {
        let mut statement = conn.prepare(&format!(
            "SELECT turn_id, events_bytes + length(coalesce(changes, ''))
             FROM turns
             WHERE {THREAD}
             ORDER BY started_at DESC, rowid DESC"
        ))?;
        statement
            .query_map(
                params![
                    owner.origin,
                    owner.user_id.to_string(),
                    workspace_id,
                    conversation_id,
                    uuid
                ],
                |row| Ok((row.get(0)?, row.get(1)?)),
            )?
            .collect::<rusqlite::Result<_>>()?
    };
    let mut total = 0_i64;
    let mut dropped = 0;
    for (index, (turn_id, size)) in sizes.iter().enumerate() {
        total = total.saturating_add(*size);
        // The newest turn always stays, whatever its size.
        if index > 0 && (index >= MAX_TURNS_PER_THREAD || total > MAX_THREAD_BYTES) {
            conn.execute("DELETE FROM turns WHERE turn_id = ?1", params![turn_id])?;
            dropped += 1;
        }
    }
    Ok(dropped)
}

/// The Doctor's look at an existing database: it opens read-only (never
/// following a symlink), passes `PRAGMA integrity_check`; its schema version.
///
/// # Errors
///
/// What SQLite said, for a person.
pub fn integrity(path: &Path) -> Result<i64, String> {
    // The folder canonical, so no-follow refuses a symlinked FILE only
    // (macOS's `/var` is a symlink higher up).
    let path = match (path.parent(), path.file_name()) {
        (Some(dir), Some(name)) => fs::canonicalize(dir).map_err(|e| e.to_string())?.join(name),
        _ => path.to_owned(),
    };
    let conn = Connection::open_with_flags(
        &path,
        OpenFlags::SQLITE_OPEN_READ_ONLY | OpenFlags::SQLITE_OPEN_NOFOLLOW,
    )
    .map_err(|e| e.to_string())?;
    let verdict: String = conn
        .query_row("PRAGMA integrity_check", [], |row| row.get(0))
        .map_err(|e| e.to_string())?;
    if verdict != "ok" {
        return Err(verdict);
    }
    conn.query_row("PRAGMA user_version", [], |row| row.get(0))
        .map_err(|e| e.to_string())
}

fn migrate(conn: &Connection) -> Result<(), HostError> {
    let version: i64 = conn
        .query_row("PRAGMA user_version", [], |row| row.get(0))
        .map_err(|e| storage("could not read the thread history", &e))?;
    match version {
        0 => conn
            .execute_batch(&format!(
                "BEGIN; {SCHEMA} {RESUME_SCHEMA} {TAKE_BACK_SCHEMA} {THREAD_SKILL_PINS_SCHEMA} \
                 {THREAD_SETTINGS_SCHEMA} PRAGMA user_version = {SCHEMA_VERSION}; COMMIT;"
            ))
            .map_err(|e| storage("could not create the thread history", &e)),
        // 8 and 9 (ADR-0068, contract 2.0): the ids of projects, agents, versions, skills and
        // chats (8) and of users (9) are GUIDs. Every table of an older store is keyed by or holds an old number, and
        // none can be read again, so the tables are dropped and made new in one step: the
        // first start with this version clears the local thread history (the stored turns and
        // their events, the resume and take-back records, the skills pinned to a thread and a
        // thread's own settings). The threads themselves are on the server, which holds
        // their messages. Nothing outside this file is touched.
        1..=8 => conn
            .execute_batch(&format!(
                "BEGIN; {DROP_ALL} {SCHEMA} {RESUME_SCHEMA} {TAKE_BACK_SCHEMA} \
                 {THREAD_SKILL_PINS_SCHEMA} {THREAD_SETTINGS_SCHEMA} \
                 PRAGMA user_version = {SCHEMA_VERSION}; COMMIT;"
            ))
            .map_err(|e| storage("could not upgrade the thread history", &e)),
        SCHEMA_VERSION => Ok(()),
        newer => Err(HostError::Storage(format!(
            "the thread history was written by a newer version of the app (schema {newer})"
        ))),
    }
}
/// Where a turn's recording is.
enum TapState {
    /// Before the turn started: its events wait here (a refused start is
    /// not history; it never showed as a turn).
    Buffering(Vec<AgentEvent>),
    Recording(Box<Recording>),
    /// No history (none configured, or the start was refused).
    Off,
}

struct Recording {
    turn: NewTurn,
    bytes: usize,
    /// The reasoning text kept, against [`MAX_TURN_THINKING_BYTES`].
    thinking_bytes: usize,
    capped: bool,
    /// Ops the writer's queue had no room for, oldest first (text merged).
    backlog: VecDeque<Op>,
}

/// The `agent://event` emitter of one turn: forwards every event to the
/// window (and the host's attention), and queues it for the history's
/// writer thread. Never touches SQLite itself.
pub struct TurnTap {
    inner: Arc<dyn EventEmitter>,
    store: Option<Arc<HistoryStore>>,
    state: Mutex<TapState>,
}

impl TurnTap {
    #[must_use]
    pub fn new(inner: Arc<dyn EventEmitter>, store: Option<Arc<HistoryStore>>) -> Arc<Self> {
        let state = if store.is_some() {
            TapState::Buffering(Vec::new())
        } else {
            TapState::Off
        };
        Arc::new(Self {
            inner,
            store,
            state: Mutex::new(state),
        })
    }

    fn state(&self) -> std::sync::MutexGuard<'_, TapState> {
        self.state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// The turn started: queue its row and what it sent so far, then
    /// record as it goes.
    pub fn activate(&self, turn: NewTurn) {
        let Some(store) = &self.store else { return };
        let mut state = self.state();
        let TapState::Buffering(buffered) = std::mem::replace(&mut *state, TapState::Off) else {
            return;
        };
        let mut recording = Box::new(Recording {
            turn: turn.clone(),
            bytes: 0,
            thinking_bytes: 0,
            capped: false,
            backlog: VecDeque::new(),
        });
        Self::queue(store, &mut recording, Op::Begin(Box::new(turn)));
        for event in &buffered {
            Self::record(store, &mut recording, event);
        }
        *state = TapState::Recording(recording);
    }

    /// The turn will not be recorded (its start was refused).
    pub fn discard(&self) {
        *self.state() = TapState::Off;
    }

    /// The files the turn changed, as it ends (before its `done`).
    pub fn changes(&self, changes: &[FileChange]) {
        let Some(store) = &self.store else { return };
        let mut state = self.state();
        let TapState::Recording(recording) = &mut *state else {
            return;
        };
        let op = Op::Changes {
            turn_id: recording.turn.turn_id.clone(),
            json: stored_changes(changes).to_string(),
        };
        Self::queue(store, recording, op);
    }

    /// Hand `op` to the writer without waiting: behind any backlog, which
    /// is drained first; what does not fit stays in the backlog (text
    /// merged into its tail).
    fn queue(store: &HistoryStore, recording: &mut Recording, op: Op) {
        let op = match recording.backlog.back_mut() {
            Some(last) => last.absorb(op),
            None => Some(op),
        };
        if let Some(op) = op {
            recording.backlog.push_back(op);
        }
        while let Some(op) = recording.backlog.pop_front() {
            match store.try_send(op) {
                Sent::Queued => {}
                Sent::Full(op) => {
                    recording.backlog.push_front(op);
                    return;
                }
                // The writer is gone (the store is closing): nothing to keep.
                Sent::Closed => {
                    recording.backlog.clear();
                    return;
                }
            }
        }
    }

    /// The turn ends: what the backlog holds goes to the writer at once,
    /// in order, past the queue's bound (it never waits: this runs on the
    /// turn's async task). The writer commits it as it takes the `Finish`.
    fn finish(store: &HistoryStore, recording: &mut Recording) {
        while let Some(op) = recording.backlog.pop_front() {
            if !store.send(op) {
                recording.backlog.clear();
                return;
            }
        }
    }

    fn record(store: &HistoryStore, recording: &mut Recording, event: &AgentEvent) {
        let turn_id = recording.turn.turn_id.clone();
        if matches!(event.kind, "text_delta" | "thinking_delta") {
            let delta = event
                .payload
                .get("text")
                .and_then(Value::as_str)
                .unwrap_or_default();
            if event.kind == "thinking_delta" {
                // A budget of its own; past it the reasoning is not kept.
                if recording.capped
                    || recording.thinking_bytes + delta.len() > MAX_TURN_THINKING_BYTES
                {
                    recording.thinking_bytes = MAX_TURN_THINKING_BYTES;
                    return;
                }
                recording.thinking_bytes += delta.len();
            } else if recording.capped || recording.bytes + delta.len() > MAX_TURN_EVENT_BYTES {
                Self::cap(store, recording);
                return;
            } else {
                recording.bytes += delta.len();
            }
            let op = Op::Text {
                turn_id,
                seq: event.seq,
                kind: event.kind,
                text: delta.to_owned(),
            };
            Self::queue(store, recording, op);
            return;
        }
        // A background process's streamed output (#1223) is live view only:
        // the tool's own result carries what the model saw, and the stream
        // would spend the turn's event budget on terminal noise.
        // The live avatar state and the exchange's queue (ADR-0061) are live
        // view only too: a reopened thread shows committed state.
        if matches!(event.kind, "tool_output_delta" | "agent_state" | "exchange") {
            return;
        }
        // `usage_total` too: the thread's token totals are the sum of its
        // turns' (#1227), which a long turn's cap must not lose.
        let essential = matches!(event.kind, "status" | "error" | "done" | "usage_total");
        let payload = bounded(event.payload.clone()).to_string();
        if !essential
            && (recording.capped || recording.bytes + payload.len() > MAX_TURN_EVENT_BYTES)
        {
            Self::cap(store, recording);
            return;
        }
        recording.bytes += payload.len();
        let op = Op::Event {
            turn_id: turn_id.clone(),
            seq: event.seq,
            kind: event.kind,
            payload,
        };
        Self::queue(store, recording, op);
        if event.kind == "done" {
            let turn = &recording.turn;
            let op = Op::Finish {
                turn_id,
                owner: turn.owner.clone(),
                workspace_id: turn.workspace_id.clone(),
                conversation_id: turn.conversation_id.clone(),
                conversation_uuid: turn.conversation_uuid.clone(),
            };
            Self::queue(store, recording, op);
            Self::finish(store, recording);
        }
    }

    fn cap(store: &HistoryStore, recording: &mut Recording) {
        if recording.capped {
            return;
        }
        recording.capped = true;
        let op = Op::Truncated {
            turn_id: recording.turn.turn_id.clone(),
        };
        Self::queue(store, recording, op);
    }
}

impl Drop for TurnTap {
    /// The tap goes away (the turn ended, or the app is quitting): what it
    /// still holds is written, so an interrupted turn keeps its text.
    fn drop(&mut self) {
        let Some(store) = &self.store else { return };
        if let TapState::Recording(recording) = &mut *self.state() {
            Self::finish(store, recording);
        }
    }
}

impl EventEmitter for TurnTap {
    fn emit(&self, event: AgentEvent) {
        if let Some(store) = &self.store {
            let mut state = self.state();
            match &mut *state {
                TapState::Buffering(buffered) => buffered.push(event.clone()),
                TapState::Recording(recording) => Self::record(store, recording, &event),
                TapState::Off => {}
            }
        }
        self.inner.emit(event);
    }

    fn emit_process(&self, event: crate::d0::processes::ProcessEvent) {
        self.inner.emit_process(event);
    }
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;
    use crate::d0::events::VecEmitter;
    use crate::testutil::{guid, guid_text};
    use rusqlite::OptionalExtension as _;
    use serde_json::json;

    fn owner(user: u128) -> Owner {
        Owner {
            origin: "https://elitea.example".into(),
            user_id: guid(user),
        }
    }

    fn new_turn(owner: Owner, turn_id: &str, conversation: &str) -> NewTurn {
        NewTurn {
            owner,
            workspace_id: "w1".into(),
            conversation_id: conversation.into(),
            conversation_uuid: Some(format!("uuid-{conversation}")),
            turn_id: turn_id.into(),
            prompt: "Fix the build".into(),
            mentions: vec!["src/main.rs".into()],
            images: Vec::new(),
            started_at: now_ms(),
        }
    }

    fn event(turn_id: &str, seq: u64, kind: &'static str, payload: Value) -> AgentEvent {
        AgentEvent {
            turn_id: turn_id.into(),
            seq,
            kind,
            payload,
        }
    }

    fn store() -> (tempfile::TempDir, Arc<HistoryStore>) {
        let root = tempfile::tempdir().unwrap();
        let store = HistoryStore::open(&root.path().join("ai.elitea.desktop")).unwrap();
        (root, Arc::new(store))
    }

    /// Play a whole turn through a tap; returns what the window received.
    fn target<'a>(
        id: &'a str,
        uuid: &'a str,
        messages: &'a HashMap<String, String>,
    ) -> ThreadCopyTarget<'a> {
        ThreadCopyTarget { id, uuid, messages }
    }

    fn play(store: &Arc<HistoryStore>, turn: NewTurn) -> Vec<AgentEvent> {
        let window = Arc::new(VecEmitter::default());
        let tap = TurnTap::new(window.clone(), Some(store.clone()));
        let id = turn.turn_id.clone();
        tap.emit(event(&id, 0, "status", json!({"phase": "resolving"})));
        tap.activate(turn);
        tap.emit(event(&id, 1, "status", json!({"phase": "running"})));
        tap.emit(event(&id, 2, "text_delta", json!({"text": "Hel"})));
        tap.emit(event(&id, 3, "text_delta", json!({"text": "lo"})));
        tap.emit(event(
            &id,
            4,
            "tool_call",
            json!({"call_id": "c1", "tool": "write_file", "args_summary": "a.txt", "remote": false}),
        ));
        tap.emit(event(
            &id,
            5,
            "tool_result",
            json!({"call_id": "c1", "ok": true, "summary": "x".repeat(MAX_EVENT_STRING * 2), "truncated": true}),
        ));
        tap.emit(event(&id, 6, "text_delta", json!({"text": "Done."})));
        tap.changes(&[FileChange {
            path: "a.txt".into(),
            status: "added",
            added: 1,
            removed: 0,
            diff: "+hi".into(),
            ..FileChange::default()
        }]);
        tap.emit(event(&id, 7, "status", json!({"phase": "done"})));
        tap.emit(event(
            &id,
            8,
            "done",
            json!({"committed": true, "conversation_id": "42", "message_ids": [], "changed_files": 1}),
        ));
        window.all()
    }

    #[test]
    fn a_turns_images_are_kept_as_thumbnails() {
        let (_root, store) = store();
        let mut turn = new_turn(owner(1), "t1", "42");
        turn.images = vec![StoredImage {
            name: "shot.png".into(),
            mime: "image/png".into(),
            bytes: 1234,
            thumbnail: Some("data:image/jpeg;base64,AAAA".into()),
        }];
        play(&store, turn.clone());
        play(&store, new_turn(owner(1), "t2", "42"));
        let turns = store.thread(&owner(1), "w1", "42").unwrap();
        assert_eq!(turns[0].images, turn.images);
        assert!(turns[1].images.is_empty());
    }

    #[test]
    fn an_existing_file_switches_to_incremental_vacuum_and_keeps_its_schema() {
        let (root, store) = store();
        play(&store, new_turn(owner(1), "t1", "42"));
        // A file from before incremental vacuum: mode NONE, same schema.
        store
            .with("no vacuum mode", |c| {
                c.execute_batch("PRAGMA auto_vacuum = NONE; VACUUM;")
            })
            .unwrap();
        drop(store);
        let path = root.path().join("ai.elitea.desktop").join(FILE_NAME);
        let mode = |path: &Path| -> i64 {
            rusqlite::Connection::open(path)
                .unwrap()
                .query_row("PRAGMA auto_vacuum", [], |row| row.get(0))
                .unwrap()
        };
        assert_eq!(mode(&path), 0, "the file starts without it");
        let reopened =
            Arc::new(HistoryStore::open(&root.path().join("ai.elitea.desktop")).unwrap());
        assert_eq!(mode(&path), 2, "the open switched it to INCREMENTAL");
        let version: i64 = rusqlite::Connection::open(&path)
            .unwrap()
            .query_row("PRAGMA user_version", [], |row| row.get(0))
            .unwrap();
        assert_eq!(version, SCHEMA_VERSION, "the schema version is untouched");
        assert_eq!(reopened.thread(&owner(1), "w1", "42").unwrap().len(), 1);
    }

    #[test]
    fn reclaim_shrinks_the_file_and_keeps_what_is_left() {
        let (_root, store) = store();
        let me = owner(1);
        play(&store, new_turn(me.clone(), "t1", "42"));
        play(&store, new_turn(me.clone(), "t2", "42"));
        assert_eq!(store.thread(&me, "w1", "42").unwrap().len(), 2);
        store.delete_thread(&me, "w1", "42").unwrap();
        // The Doctor's `history.vacuum`: stop the writer, VACUUM, start it
        // again. The file held a whole deleted thread.
        let before = store.reclaim().unwrap();
        assert!(before > 0, "the file held bytes");
        assert!(store.thread(&me, "w1", "42").unwrap().is_empty());
        play(&store, new_turn(me.clone(), "t3", "42"));
        assert_eq!(store.thread(&me, "w1", "42").unwrap().len(), 1);
    }

    #[test]
    fn a_new_file_is_vacuumed_incrementally() {
        let (root, _store) = store();
        let conn =
            rusqlite::Connection::open(root.path().join("ai.elitea.desktop").join(FILE_NAME))
                .unwrap();
        let mode: i64 = conn
            .query_row("PRAGMA auto_vacuum", [], |row| row.get(0))
            .unwrap();
        assert_eq!(mode, 2, "2 = INCREMENTAL");
        let version: i64 = conn
            .query_row("PRAGMA user_version", [], |row| row.get(0))
            .unwrap();
        assert_eq!(version, SCHEMA_VERSION);
    }

    #[test]
    fn an_idle_writer_folds_its_wal_into_the_database() {
        let root = tempfile::tempdir().unwrap();
        let store =
            Arc::new(HistoryStore::open_at(root.path(), Duration::from_millis(200)).unwrap());
        let me = owner(1);
        play(&store, new_turn(me.clone(), "t1", "42"));
        store.flush();
        // The turn's bytes are in the WAL now. Let the writer sit idle, and
        // its idle checkpoint folds them back into the main file.
        std::thread::sleep(Duration::from_millis(600));
        let wal = store
            .path()
            .with_file_name(format!("{FILE_NAME}-wal"))
            .metadata()
            .map(|meta| meta.len())
            .unwrap_or(0);
        assert!(
            wal <= 32,
            "the idle checkpoint leaves no turn bytes in the wal (holds {wal})"
        );
        // The turn is still readable through the store.
        assert_eq!(store.thread(&me, "w1", "42").unwrap().len(), 1);
    }

    #[test]
    fn retention_forgets_a_thread_idle_past_the_cutoff() {
        let root = tempfile::tempdir().unwrap();
        let store =
            Arc::new(HistoryStore::open_at(root.path(), Duration::from_millis(200)).unwrap());
        // The store's writer is idle; a second connection inserts three
        // threads: one whose two turns finished days ago, one finished just
        // now, and one with an old finished turn and a turn still running.
        // A thread is its turns: there is no thread table.
        {
            let conn = rusqlite::Connection::open(store.path()).unwrap();
            conn.execute_batch("PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL")
                .unwrap();
            let insert = |turn: &str, thread: &str, finished: Option<i64>| {
                conn.execute(
                    "INSERT INTO turns (turn_id, origin, user_id, workspace_id, conversation_id, conversation_uuid, prompt, mentions, started_at, finished_at, events_bytes)
                     VALUES (?1, 'https://a.example', ?5, 'w1', ?2, ?3, '', '[]', 0, ?4, 0)",
                    rusqlite::params![turn, format!("t-{thread}"), format!("uuid-{thread}"), finished, guid_text(1)],
                )
                .unwrap();
            };
            let days_ago = |days: i64| Some(now_ms() - days * 86_400 * 1_000);
            insert("turn-old-1", "old", days_ago(3));
            insert("turn-old-2", "old", days_ago(2));
            insert("turn-new", "new", Some(now_ms()));
            insert("turn-live-1", "live", days_ago(3));
            insert("turn-live-2", "live", None);
        }
        // The check counts the idle threads; the repair forgets the same.
        assert_eq!(store.idle_threads(1).unwrap(), 1, "one thread is idle");
        let pruned = store.prune_idle(1).unwrap();
        assert_eq!(pruned, 1, "one thread (of two turns) is forgotten");
        let threads = store.workspace_threads("w1").unwrap();
        let uuids: Vec<&str> = threads.iter().map(|(_, _, u)| u.as_str()).collect();
        assert!(
            uuids.contains(&"uuid-live"),
            "a thread with a running turn stays: {uuids:?}"
        );
        // The idle thread and its turns are gone; the fresh one stays.
        let me = owner(1);
        assert!(store.thread(&me, "w1", "t-old").unwrap().is_empty());
        let threads = store.workspace_threads("w1").unwrap();
        let uuids: Vec<&str> = threads.iter().map(|(_, _, u)| u.as_str()).collect();
        assert!(
            uuids.contains(&"uuid-new"),
            "the fresh thread stays: {uuids:?}"
        );
        assert!(
            !uuids.contains(&"uuid-old"),
            "the idle thread goes: {uuids:?}"
        );
    }

    #[test]
    fn a_turn_round_trips_and_replays_as_it_was_emitted() {
        let (_root, store) = store();
        let sent = play(&store, new_turn(owner(1), "t1", "42"));
        assert_eq!(sent.len(), 9, "every event reaches the window");

        let turns = store.thread(&owner(1), "w1", "42").unwrap();
        assert_eq!(turns.len(), 1);
        let turn = &turns[0];
        assert_eq!(turn.prompt, "Fix the build");
        assert_eq!(turn.mentions, ["src/main.rs"]);
        assert_eq!(turn.state, "done");
        assert!(turn.finished_at.is_some());
        assert_eq!(turn.changes.as_ref().unwrap()[0]["path"], "a.txt");
        // The buffered `resolving` is stored; consecutive deltas are one row,
        // numbered by the last delta it holds.
        let compact: Vec<(u64, &str)> = turn
            .events
            .iter()
            .map(|e| (e.seq, e.kind.as_str()))
            .collect();
        assert_eq!(
            compact,
            [
                (0, "status"),
                (1, "status"),
                (3, "text_delta"),
                (4, "tool_call"),
                (5, "tool_result"),
                (6, "text_delta"),
                (7, "status"),
                (8, "done"),
            ]
        );
        assert_eq!(turn.events[2].payload["text"], "Hello");
        assert_eq!(turn.events[5].payload["text"], "Done.");
        // Folding the stored stream gives the text the window saw.
        let replayed: String = turn
            .events
            .iter()
            .filter(|e| e.kind == "text_delta")
            .map(|e| e.payload["text"].as_str().unwrap())
            .collect();
        let live: String = sent
            .iter()
            .filter(|e| e.kind == "text_delta")
            .map(|e| e.payload["text"].as_str().unwrap())
            .collect();
        assert_eq!(replayed, live);
        // A long tool result is cut, not dropped.
        let summary = turn.events[4].payload["summary"].as_str().unwrap();
        assert!(summary.len() <= MAX_EVENT_STRING + 3, "{}", summary.len());
        // The UUID finds the same thread.
        assert_eq!(store.thread(&owner(1), "w1", "uuid-42").unwrap().len(), 1);
    }

    /// The text rows of a turn as stored (seq, text), read raw: no flush.
    fn text_rows(store: &HistoryStore, turn_id: &str) -> Vec<(i64, String)> {
        store
            .with("text", |conn| {
                let mut statement = conn.prepare(
                    "SELECT seq, payload FROM events
                     WHERE turn_id = ?1 AND kind = 'text_delta' ORDER BY seq",
                )?;
                statement
                    .query_map(params![turn_id], |row| {
                        let payload: String = row.get(1)?;
                        let value: Value = serde_json::from_str(&payload).unwrap();
                        Ok((row.get(0)?, value["text"].as_str().unwrap().to_owned()))
                    })?
                    .collect()
            })
            .unwrap()
    }

    /// Wait (bounded) for the writer thread to have committed `condition`.
    fn eventually(mut condition: impl FnMut() -> bool) -> bool {
        let deadline = Instant::now() + Duration::from_secs(5);
        while Instant::now() < deadline {
            if condition() {
                return true;
            }
            std::thread::sleep(Duration::from_millis(20));
        }
        condition()
    }

    #[test]
    fn text_is_appended_in_chunks_and_never_rewritten() {
        let (_root, store) = store();
        // Any UPDATE of a stored event fails the writer's batch (and so the test).
        store
            .with("trigger", |conn| {
                conn.execute_batch(
                    "CREATE TRIGGER no_rewrite BEFORE UPDATE ON events
                     BEGIN SELECT RAISE(FAIL, 'an event row was rewritten'); END;",
                )
            })
            .unwrap();
        let window = Arc::new(VecEmitter::default());
        let tap = TurnTap::new(window.clone(), Some(store.clone()));
        tap.activate(new_turn(owner(1), "t1", "42"));
        // 5,000 deltas, the writer made to commit every 100 (as its timer would).
        for seq in 0..5_000_u64 {
            tap.emit(event("t1", seq, "text_delta", json!({"text": "x"})));
            if seq % 100 == 99 {
                store.flush();
            }
        }
        tap.emit(event("t1", 5_000, "done", json!({"committed": true})));
        let rows = text_rows(&store, "t1");
        // Linear: 50 appended chunks of 100 bytes, not one row rewritten 5,000 times.
        assert_eq!(rows.len(), 50);
        assert!(rows.iter().all(|(_, text)| text.len() == 100));
        assert_eq!(rows[0].0, 99, "a chunk is numbered by its last delta");
        let turn = &store.thread(&owner(1), "w1", "42").unwrap()[0];
        assert_eq!(turn.state, "done");
        // Replay equals the live stream.
        let replayed: String = turn
            .events
            .iter()
            .filter(|e| e.kind == "text_delta")
            .map(|e| e.payload["text"].as_str().unwrap())
            .collect();
        let live: String = window
            .all()
            .iter()
            .filter(|e| e.kind == "text_delta")
            .map(|e| e.payload["text"].as_str().unwrap())
            .collect();
        assert_eq!(replayed, live);
        let bytes: i64 = store
            .with("bytes", |conn| {
                conn.query_row(
                    "SELECT events_bytes FROM turns WHERE turn_id = 't1'",
                    [],
                    |row| row.get(0),
                )
            })
            .unwrap();
        assert!(
            bytes < 5_000 + 50 * 16 + 100,
            "{bytes} bytes for 5,000 of text"
        );
    }

    #[test]
    fn the_unwritten_tail_is_at_most_one_batch() {
        let (_root, store) = store();
        let tap = TurnTap::new(Arc::new(VecEmitter::default()), Some(store.clone()));
        tap.activate(new_turn(owner(1), "t1", "42"));
        // Past the size threshold: written without any read or later event.
        let chunk = "b".repeat(1024);
        for seq in 0..(FLUSH_BYTES / 1024 + 1) {
            tap.emit(event(
                "t1",
                u64::try_from(seq).unwrap(),
                "text_delta",
                json!({"text": chunk}),
            ));
        }
        assert!(eventually(|| {
            text_rows(&store, "t1")
                .iter()
                .map(|(_, t)| t.len())
                .sum::<usize>()
                >= FLUSH_BYTES
        }));
        // A small tail: written by the writer's timer.
        tap.emit(event("t1", 1_000, "text_delta", json!({"text": "tail"})));
        assert!(eventually(|| text_rows(&store, "t1").last().is_some_and(
            |(seq, text)| *seq == 1_000 && text.ends_with("tail")
        )));
    }

    #[test]
    fn a_read_and_a_dropped_tap_see_the_unwritten_text() {
        let (_root, store) = store();
        let tap = TurnTap::new(Arc::new(VecEmitter::default()), Some(store.clone()));
        tap.activate(new_turn(owner(1), "t1", "42"));
        tap.emit(event("t1", 0, "text_delta", json!({"text": "Hel"})));
        // The page reopens the thread while the turn runs.
        let turns = store.thread(&owner(1), "w1", "42").unwrap();
        assert_eq!(turns[0].events[0].payload["text"], "Hel");
        tap.emit(event("t1", 1, "text_delta", json!({"text": "lo"})));
        // The app quits mid-answer: the tap goes, and the exit flushes.
        drop(tap);
        store.flush();
        let again = HistoryStore::open(store.path().parent().unwrap()).unwrap();
        let turns = again.thread(&owner(1), "w1", "42").unwrap();
        let text: String = turns[0]
            .events
            .iter()
            .map(|e| e.payload["text"].as_str().unwrap())
            .collect();
        assert_eq!(text, "Hello");
        assert_eq!(turns[0].events.last().unwrap().seq, 1);
        assert_eq!(turns[0].state, "interrupted");
    }

    #[test]
    fn emit_never_waits_for_the_writer() {
        let (_root, store) = store();
        // Hold the writer's database lock so every commit stalls.
        let blocker = Connection::open(store.path()).unwrap();
        blocker.execute_batch("BEGIN IMMEDIATE;").unwrap();
        let window = Arc::new(VecEmitter::default());
        let tap = TurnTap::new(window.clone(), Some(store.clone()));
        tap.activate(new_turn(owner(1), "t1", "42"));
        let started = Instant::now();
        for seq in 0..(CHANNEL_CAPACITY as u64 * 3) {
            let kind = if seq % 2 == 0 { "text_delta" } else { "status" };
            let payload = if kind == "status" {
                json!({"phase": "running"})
            } else {
                json!({"text": "x"})
            };
            tap.emit(event("t1", seq, kind, payload));
        }
        assert!(
            started.elapsed() < Duration::from_secs(2),
            "emit waited on SQLite ({:?})",
            started.elapsed()
        );
        assert_eq!(window.all().len(), CHANNEL_CAPACITY * 3);
        blocker.execute_batch("ROLLBACK;").unwrap();
        drop(tap);
        let turn = &store.thread(&owner(1), "w1", "42").unwrap()[0];
        assert_eq!(turn.events.len(), CHANNEL_CAPACITY * 3, "nothing was lost");
    }

    #[test]
    fn the_end_of_a_turn_never_waits_for_the_writer() {
        let (_root, store) = store();
        // Hold the writer's database lock: every commit stalls (5 s busy).
        let blocker = Connection::open(store.path()).unwrap();
        blocker.execute_batch("BEGIN IMMEDIATE;").unwrap();
        let tap = TurnTap::new(Arc::new(VecEmitter::default()), Some(store.clone()));
        tap.activate(new_turn(owner(1), "t1", "42"));
        tap.emit(event("t1", 0, "status", json!({"phase": "running"})));
        // Past the queue's bound: the tap holds a backlog when `done` comes.
        for seq in 1..(CHANNEL_CAPACITY as u64 * 2) {
            tap.emit(event("t1", seq, "status", json!({"phase": "running"})));
        }
        let started = Instant::now();
        let last = CHANNEL_CAPACITY as u64 * 2;
        tap.emit(event("t1", last, "done", json!({"committed": true})));
        drop(tap);
        assert!(
            started.elapsed() < Duration::from_secs(1),
            "the turn's end waited on SQLite ({:?})",
            started.elapsed()
        );
        blocker.execute_batch("ROLLBACK;").unwrap();
        let turn = &store.thread(&owner(1), "w1", "42").unwrap()[0];
        assert_eq!(turn.state, "done");
        assert_eq!(
            turn.events.len(),
            CHANNEL_CAPACITY * 2 + 1,
            "the backlog was handed over whole, in order"
        );
        assert!(turn.finished_at.is_some());
    }

    #[test]
    fn an_async_read_does_not_hold_a_runtime_worker() {
        let (_root, store) = store();
        let tap = TurnTap::new(Arc::new(VecEmitter::default()), Some(store.clone()));
        // The writer stalls on a lock held for a second, with a write pending.
        let blocker = Connection::open(store.path()).unwrap();
        blocker.execute_batch("BEGIN IMMEDIATE;").unwrap();
        tap.activate(new_turn(owner(1), "t1", "42"));
        let release = std::thread::spawn(move || {
            std::thread::sleep(Duration::from_secs(1));
            blocker.execute_batch("ROLLBACK;").unwrap();
        });
        // One worker: a read that blocked it would stall the timer below.
        let runtime = tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
            .unwrap();
        let (ticked, read) = runtime.block_on(async {
            let reading = tokio::spawn({
                let store = store.clone();
                async move {
                    store
                        .read_thread(owner(1), "w1".into(), "42".into())
                        .await
                        .unwrap()
                }
            });
            tokio::task::yield_now().await;
            let started = Instant::now();
            tokio::time::sleep(Duration::from_millis(20)).await;
            let ticked = started.elapsed();
            (ticked, reading.await.unwrap())
        });
        release.join().unwrap();
        assert!(
            ticked < Duration::from_millis(500),
            "the read held the runtime's only worker ({ticked:?})"
        );
        assert_eq!(read.len(), 1);
        drop(tap);
    }

    #[test]
    fn a_thread_started_under_both_spellings_is_pruned_as_one() {
        let (_root, store) = store();
        for index in 0..MAX_TURNS_PER_THREAD + 4 {
            // The UI started some turns with the id, some with the UUID.
            let spelling = if index % 2 == 0 { "42" } else { "uuid-42" };
            let mut turn = new_turn(owner(1), &format!("t{index}"), spelling);
            turn.conversation_uuid = Some("uuid-42".into());
            turn.started_at = i64::try_from(index).unwrap();
            play(&store, turn);
        }
        for spelling in ["42", "uuid-42"] {
            let turns = store.thread(&owner(1), "w1", spelling).unwrap();
            assert_eq!(turns.len(), MAX_TURNS_PER_THREAD, "{spelling}");
            assert_eq!(turns[0].turn_id, "t4", "the oldest went first");
        }
    }

    #[test]
    fn moving_the_history_aside_keeps_its_wal_and_starts_afresh() {
        let (_root, store) = store();
        play(&store, new_turn(owner(1), "t1", "42"));
        let dir = store.path().parent().unwrap().to_owned();
        let first = store.move_aside().unwrap();
        let name = first.file_name().unwrap().to_string_lossy().into_owned();
        assert!(name.starts_with("threads.sqlite.broken-"), "{name}");
        // The copy is whole where it lies: its turn is there.
        assert_eq!(integrity(&first.join(FILE_NAME)).unwrap(), SCHEMA_VERSION);
        let copy = Connection::open(first.join(FILE_NAME)).unwrap();
        let kept: i64 = copy
            .query_row("SELECT count(*) FROM turns", [], |row| row.get(0))
            .unwrap();
        assert_eq!(kept, 1);
        drop(copy);
        // The store goes on, empty, and records again.
        assert!(store.thread(&owner(1), "w1", "42").unwrap().is_empty());
        play(&store, new_turn(owner(1), "t2", "42"));
        assert_eq!(store.thread(&owner(1), "w1", "42").unwrap().len(), 1);
        // A second move never overwrites the first.
        let second = store.move_aside().unwrap();
        assert_ne!(first, second);
        assert!(first.join(FILE_NAME).exists() && second.join(FILE_NAME).exists());
        assert!(dir.join(FILE_NAME).exists(), "a fresh database");
    }

    #[test]
    fn another_account_or_deployment_never_sees_the_thread() {
        let (_root, store) = store();
        play(&store, new_turn(owner(1), "t1", "42"));
        assert!(store.thread(&owner(2), "w1", "42").unwrap().is_empty());
        let elsewhere = Owner {
            origin: "https://other.example".into(),
            user_id: guid(1),
        };
        assert!(store.thread(&elsewhere, "w1", "42").unwrap().is_empty());
        assert!(store.thread(&owner(1), "w2", "42").unwrap().is_empty());
        assert!(store.thread(&owner(1), "w1", "43").unwrap().is_empty());
        // Nor can it delete it.
        assert_eq!(store.delete_thread(&owner(2), "w1", "42").unwrap(), 0);
        assert_eq!(store.thread(&owner(1), "w1", "42").unwrap().len(), 1);
    }

    #[test]
    fn a_fork_copies_the_turns_up_to_the_fork_point_into_the_new_thread() {
        let (_root, store) = store();
        let mut first = new_turn(owner(1), "t1", "42");
        first.started_at = 1;
        let mut second = new_turn(owner(1), "t2", "42");
        second.started_at = 2;
        let mut third = new_turn(owner(1), "t3", "42");
        third.started_at = 3;
        play(&store, first);
        play(&store, second);
        play(&store, third);
        play(&store, new_turn(owner(1), "other", "43"));
        play(&store, new_turn(owner(2), "foreign", "42"));
        let none = HashSet::new();
        let unmapped = HashMap::new();

        // Up to and including t2, addressed by the source's UUID.
        let copied = store
            .copy_thread(
                &owner(1),
                "w1",
                "uuid-42",
                target("50", "uuid-50", &unmapped),
                Some("t2"),
                &none,
            )
            .unwrap();
        assert_eq!(copied, ThreadCopy::Copied(2));
        let fork = store.thread(&owner(1), "w1", "50").unwrap();
        assert_eq!(fork.len(), 2);
        assert!(fork.iter().all(|turn| turn.conversation_id == "50"
            && turn.conversation_uuid.as_deref() == Some("uuid-50")));
        assert!(
            fork.iter()
                .all(|turn| !["t1", "t2", "t3"].contains(&turn.turn_id.as_str()))
        );
        assert_eq!(fork[0].started_at, 1);
        assert_eq!(fork[1].started_at, 2);
        let source = store.thread(&owner(1), "w1", "42").unwrap();
        assert_eq!(
            fork[0].events,
            source[0]
                .events
                .iter()
                .map(|e| StoredEvent {
                    turn_id: fork[0].turn_id.clone(),
                    ..e.clone()
                })
                .collect::<Vec<_>>()
        );
        assert_eq!(fork[0].changes, source[0].changes);
        assert_eq!(fork[0].state, "done");
        // The source and the other threads are as they were.
        assert_eq!(source.len(), 3);
        assert_eq!(store.thread(&owner(1), "w1", "43").unwrap().len(), 1);
        assert_eq!(store.thread(&owner(2), "w1", "42").unwrap().len(), 1);
        assert_eq!(store.thread(&owner(1), "w1", "uuid-50").unwrap().len(), 2);

        // A second copy into a thread with turns copies nothing.
        assert_eq!(
            store
                .copy_thread(
                    &owner(1),
                    "w1",
                    "42",
                    target("50", "uuid-50", &unmapped),
                    None,
                    &none
                )
                .unwrap(),
            ThreadCopy::TargetNotEmpty
        );
        assert_eq!(store.thread(&owner(1), "w1", "50").unwrap().len(), 2);
        // The whole thread, less a running turn.
        let running: HashSet<String> = ["t3".to_owned()].into();
        assert_eq!(
            store
                .copy_thread(
                    &owner(1),
                    "w1",
                    "42",
                    target("51", "uuid-51", &unmapped),
                    None,
                    &running
                )
                .unwrap(),
            ThreadCopy::Copied(2)
        );
        // A fork point of another thread, or another account's thread.
        assert_eq!(
            store
                .copy_thread(
                    &owner(1),
                    "w1",
                    "42",
                    target("52", "uuid-52", &unmapped),
                    Some("other"),
                    &none
                )
                .unwrap(),
            ThreadCopy::UnknownTurn
        );
        assert_eq!(
            store
                .copy_thread(
                    &owner(3),
                    "w1",
                    "42",
                    target("53", "uuid-53", &unmapped),
                    None,
                    &none
                )
                .unwrap(),
            ThreadCopy::Copied(0)
        );
        assert_eq!(
            store
                .copy_thread(
                    &owner(2),
                    "w1",
                    "42",
                    target("54", "uuid-54", &unmapped),
                    Some("t1"),
                    &none
                )
                .unwrap(),
            ThreadCopy::UnknownTurn
        );
        assert!(store.thread(&owner(1), "w1", "52").unwrap().is_empty());
        assert!(store.thread(&owner(3), "w1", "53").unwrap().is_empty());
    }

    #[test]
    fn a_fork_copies_the_source_threads_skill_pins() {
        let (_root, store) = store();
        let me = owner(1);
        play(&store, new_turn(owner(1), "t1", "42"));
        for id in [3_u128, 1] {
            store
                .thread_skill_pin(&me, "w1", "42", pin(guid(id)), 5)
                .unwrap();
        }
        let none = HashSet::new();
        let unmapped = HashMap::new();
        let copied = store
            .copy_thread(
                &me,
                "w1",
                "uuid-42",
                target("50", "uuid-50", &unmapped),
                None,
                &none,
            )
            .unwrap();
        assert_eq!(copied, ThreadCopy::Copied(1));
        let forked: Vec<SkillId> = store
            .thread_skill_pins(&me, "w1", "50")
            .unwrap()
            .iter()
            .map(|held| held.skill_id)
            .collect();
        assert_eq!(forked, vec![guid(3), guid(1)], "same pins, same order");
        // The source keeps its own, and the two are independent afterwards.
        assert!(store.thread_skill_unpin(&me, "w1", "50", guid(3)).unwrap());
        assert_eq!(store.thread_skill_pins(&me, "w1", "42").unwrap().len(), 2);
    }

    #[test]
    fn a_fork_of_a_fork_names_the_copied_messages() {
        let (_root, store) = store();
        let window = Arc::new(VecEmitter::default());
        let tap = TurnTap::new(window, Some(store.clone()));
        tap.emit(event("t1", 0, "status", json!({"phase": "resolving"})));
        tap.activate(new_turn(owner(1), "t1", "42"));
        tap.emit(event("t1", 1, "text_delta", json!({"text": "Hi"})));
        tap.emit(event(
            "t1",
            2,
            "done",
            json!({"committed": true, "conversation_id": "42", "message_ids": ["q-a", "a-a", "other"], "changed_files": 0}),
        ));
        let none = HashSet::new();
        // The server fork A -> B copied q-a and a-a.
        let a_to_b: HashMap<String, String> = [("q-a", "q-b"), ("a-a", "a-b")]
            .into_iter()
            .map(|(from, to)| (from.to_owned(), to.to_owned()))
            .collect();
        assert_eq!(
            store
                .copy_thread(
                    &owner(1),
                    "w1",
                    "42",
                    target("50", "uuid-50", &a_to_b),
                    None,
                    &none
                )
                .unwrap(),
            ThreadCopy::Copied(1)
        );
        let fork = store.thread(&owner(1), "w1", "50").unwrap();
        let done = fork[0].events.iter().find(|e| e.kind == "done").unwrap();
        // B's turn names B's messages, so its fork point is a message of B;
        // an id the fork did not copy is kept.
        assert_eq!(done.payload["message_ids"], json!(["q-b", "a-b", "other"]));
        assert_eq!(done.payload["committed"], json!(true));
        let text = fork[0]
            .events
            .iter()
            .find(|e| e.kind == "text_delta")
            .unwrap();
        assert_eq!(text.payload, json!({"text": "Hi"}));
        // The source keeps its own ids.
        let source = store.thread(&owner(1), "w1", "42").unwrap();
        let done = source[0].events.iter().find(|e| e.kind == "done").unwrap();
        assert_eq!(done.payload["message_ids"], json!(["q-a", "a-a", "other"]));

        // Forking B at its copied turn (B -> C) names C's messages in turn.
        let b_to_c: HashMap<String, String> = [("q-b", "q-c"), ("a-b", "a-c")]
            .into_iter()
            .map(|(from, to)| (from.to_owned(), to.to_owned()))
            .collect();
        let copied_turn = fork[0].turn_id.clone();
        assert_eq!(
            store
                .copy_thread(
                    &owner(1),
                    "w1",
                    "50",
                    target("60", "uuid-60", &b_to_c),
                    Some(&copied_turn),
                    &none,
                )
                .unwrap(),
            ThreadCopy::Copied(1)
        );
        let second = store.thread(&owner(1), "w1", "60").unwrap();
        let done = second[0].events.iter().find(|e| e.kind == "done").unwrap();
        assert_eq!(done.payload["message_ids"], json!(["q-c", "a-c", "other"]));
    }

    #[test]
    fn a_refused_start_is_not_history() {
        let (_root, store) = store();
        let window = Arc::new(VecEmitter::default());
        let tap = TurnTap::new(window.clone(), Some(store.clone()));
        tap.emit(event("t1", 0, "status", json!({"phase": "resolving"})));
        tap.emit(event(
            "t1",
            1,
            "error",
            json!({"code": "workspace_busy", "message": "busy"}),
        ));
        tap.discard();
        tap.emit(event("t1", 2, "status", json!({"phase": "error"})));
        assert_eq!(window.all().len(), 3);
        assert!(store.thread(&owner(1), "w1", "42").unwrap().is_empty());
    }

    #[test]
    fn an_unfinished_turn_reads_as_interrupted() {
        let (_root, store) = store();
        let tap = TurnTap::new(Arc::new(VecEmitter::default()), Some(store.clone()));
        tap.activate(new_turn(owner(1), "t1", "42"));
        tap.emit(event("t1", 0, "status", json!({"phase": "running"})));
        // The app quits here: the tap is dropped and the exit path flushes the
        // writer (without it, the new store below can read before the old
        // writer's background commit lands). A new launch reads it back.
        drop(tap);
        store.flush();
        let again = HistoryStore::open(store.path().parent().unwrap()).unwrap();
        let turns = again.thread(&owner(1), "w1", "42").unwrap();
        assert_eq!(turns[0].state, "interrupted");
        assert_eq!(turns[0].finished_at, None);
        assert_eq!(turns[0].events.len(), 1);
    }

    fn resume_record(turn_id: &str, root: Option<&str>, started_at: i64) -> ResumeRecord {
        ResumeRecord {
            workspace_id: "w1".into(),
            turn_id: turn_id.into(),
            owner: owner(1),
            conversation_id: json!(guid_text(42)),
            conversation_uuid: Some("uuid-42".into()),
            project_id: guid(1),
            application_id: guid(5),
            version_id: guid(9),
            mode: ResumeMode::Bypass,
            grant: root.map(|_| json!({"grant_id": "g", "continue_step_limit": true})),
            chain_root_execution_id: root.map(str::to_owned),
            continuation_index: 0,
            kind: None,
            execution_id: format!("exec-{turn_id}"),
            last_committed_execution_id: None,
            request: Some("Fix the build".into()),
            brief: None,
            last_check: None,
            started_at,
            updated_at: started_at,
            deadline_at: started_at + 1000,
            transcript: None,
        }
    }

    /// ADR-0045 decision 7: a turn's start writes its record, its commit
    /// updates it while the chain goes on, the chain's next turn keeps the
    /// chain's start and deadline, and the turn's end deletes only its own.
    #[test]
    fn a_resume_record_is_written_updated_and_deleted() {
        let (_root, store) = store();
        store.resume_put(resume_record("t1", Some("root"), 10));
        let records = store.resume_records().unwrap();
        assert_eq!(records, vec![resume_record("t1", Some("root"), 10)]);

        let brief = json!({"goal": "Fix the build."});
        let check = json!({"outcome": "not_met"});
        let transcript = "\n## Turn 1\nAnswer: The build fails in auth.\n";
        store.resume_committed(
            "w1",
            "t1",
            "exec-t1",
            ResumeProgress {
                brief: Some(brief.clone()),
                last_check: Some(check.clone()),
                transcript: Some(transcript.into()),
            },
        );
        let committed = &store.resume_records().unwrap()[0];
        assert_eq!(committed.transcript.as_deref(), Some(transcript));
        assert_eq!(
            committed.last_committed_execution_id.as_deref(),
            Some("exec-t1")
        );
        assert_eq!(committed.brief.as_ref(), Some(&brief));
        assert_eq!(committed.last_check.as_ref(), Some(&check));

        // The chain's next turn replaces it, keeping the chain's start,
        // deadline and last committed step.
        let mut next = resume_record("t2", Some("root"), 50);
        next.continuation_index = 1;
        next.kind = Some("step_limit".into());
        next.brief = Some(brief.clone());
        store.resume_put(next);
        let records = store.resume_records().unwrap();
        assert_eq!(records.len(), 1);
        assert_eq!(records[0].turn_id, "t2");
        assert_eq!(records[0].continuation_index, 1);
        assert_eq!(records[0].started_at, 10);
        assert_eq!(records[0].deadline_at, 1010);
        assert_eq!(
            records[0].last_committed_execution_id.as_deref(),
            Some("exec-t1")
        );
        assert_eq!(records[0].mode, ResumeMode::Bypass);

        // The old turn's delete leaves the new turn's record.
        store.resume_delete("w1", "t1");
        assert_eq!(store.resume_records().unwrap().len(), 1);
        store.resume_delete("w1", "t2");
        assert!(store.resume_records().unwrap().is_empty());

        // A new chain (or a turn without one) starts afresh.
        store.resume_put(resume_record("t3", None, 70));
        store.resume_put(resume_record("t4", None, 90));
        let records = store.resume_records().unwrap();
        assert_eq!(records[0].turn_id, "t4");
        assert_eq!(records[0].started_at, 90);
        assert_eq!(records[0].grant, None);
        // Removing the workspace removes its record.
        store.delete_workspace("w1").unwrap();
        assert!(store.resume_records().unwrap().is_empty());
    }

    /// An interrupted turn with a record is `resumable`; one without is not.
    #[test]
    fn an_interrupted_turn_with_a_record_is_resumable() {
        let (_root, store) = store();
        for id in ["t1", "t2"] {
            let tap = TurnTap::new(Arc::new(VecEmitter::default()), Some(store.clone()));
            tap.activate(new_turn(owner(1), id, "42"));
            tap.emit(event(id, 0, "status", json!({"phase": "running"})));
            drop(tap);
        }
        store.resume_put(resume_record("t2", None, now_ms()));
        let turns = store.thread(&owner(1), "w1", "42").unwrap();
        assert_eq!(
            turns
                .iter()
                .map(|t| (t.turn_id.as_str(), t.resumable))
                .collect::<Vec<_>>(),
            vec![("t1", false), ("t2", true)]
        );
        // Another account never sees it as its own.
        assert!(store.thread(&owner(2), "w1", "42").unwrap().is_empty());
    }

    #[test]
    fn deleting_a_thread_or_a_workspace_removes_its_rows() {
        let (_root, store) = store();
        play(&store, new_turn(owner(1), "t1", "42"));
        play(&store, new_turn(owner(1), "t2", "43"));
        play(&store, new_turn(owner(2), "t3", "42"));
        assert_eq!(store.delete_thread(&owner(1), "w1", "42").unwrap(), 1);
        assert!(store.thread(&owner(1), "w1", "42").unwrap().is_empty());
        assert_eq!(store.thread(&owner(1), "w1", "43").unwrap().len(), 1);
        // Removing the workspace forgets it for every account, events too.
        assert_eq!(store.delete_workspace("w1").unwrap(), 2);
        assert!(store.thread(&owner(2), "w1", "42").unwrap().is_empty());
        let events: i64 = store
            .with("count", |conn| {
                conn.query_row("SELECT count(*) FROM events", [], |row| row.get(0))
            })
            .unwrap();
        assert_eq!(events, 0);
    }

    #[test]
    fn a_thread_keeps_its_newest_turns() {
        let (_root, store) = store();
        for index in 0..MAX_TURNS_PER_THREAD + 3 {
            let mut turn = new_turn(owner(1), &format!("t{index}"), "42");
            turn.started_at = i64::try_from(index).unwrap();
            play(&store, turn);
        }
        let turns = store.thread(&owner(1), "w1", "42").unwrap();
        assert_eq!(turns.len(), MAX_TURNS_PER_THREAD);
        assert_eq!(turns[0].turn_id, "t3");
    }

    #[test]
    fn a_huge_turn_keeps_its_ending() {
        let (_root, store) = store();
        let tap = TurnTap::new(Arc::new(VecEmitter::default()), Some(store.clone()));
        tap.activate(new_turn(owner(1), "t1", "42"));
        let chunk = "y".repeat(MAX_EVENT_STRING);
        let mut seq = 0;
        for _ in 0..(MAX_TURN_EVENT_BYTES / MAX_EVENT_STRING + 10) {
            tap.emit(event(
                "t1",
                seq,
                "tool_call",
                json!({"call_id": format!("c{seq}"), "tool": "t", "args_summary": chunk, "remote": false}),
            ));
            seq += 1;
        }
        tap.emit(event("t1", seq, "done", json!({"committed": true})));
        let turn = &store.thread(&owner(1), "w1", "42").unwrap()[0];
        assert!(turn.events_truncated);
        assert_eq!(turn.state, "done", "the ending is always kept");
        assert!(turn.events.len() < usize::try_from(seq).unwrap());
    }

    #[test]
    fn reasoning_has_a_budget_of_its_own() {
        let (_root, store) = store();
        let tap = TurnTap::new(Arc::new(VecEmitter::default()), Some(store.clone()));
        tap.activate(new_turn(owner(1), "t1", "42"));
        let chunk = "r".repeat(MAX_EVENT_STRING);
        let mut seq = 0;
        // Half again the reasoning budget, then answer and tool steps that
        // fit the turn's own budget only when the reasoning is not counted.
        for _ in 0..(MAX_TURN_THINKING_BYTES * 3 / 2 / MAX_EVENT_STRING) {
            tap.emit(event("t1", seq, "thinking_delta", json!({"text": chunk})));
            seq += 1;
        }
        tap.emit(event("t1", seq, "thinking_end", json!({"chars": 1})));
        seq += 1;
        let steps = (MAX_TURN_EVENT_BYTES - MAX_TURN_THINKING_BYTES) / (MAX_EVENT_STRING + 256);
        for _ in 0..steps {
            tap.emit(event(
                "t1",
                seq,
                "tool_call",
                json!({"call_id": format!("c{seq}"), "tool": "t", "args_summary": "a".repeat(MAX_EVENT_STRING), "remote": false}),
            ));
            seq += 1;
        }
        tap.emit(event(
            "t1",
            seq,
            "text_delta",
            json!({"text": "the answer"}),
        ));
        tap.emit(event("t1", seq + 1, "done", json!({"committed": true})));
        let turn = &store.thread(&owner(1), "w1", "42").unwrap()[0];
        assert!(!turn.events_truncated, "reasoning never truncates the turn");
        let thinking: usize = turn
            .events
            .iter()
            .filter(|e| e.kind == "thinking_delta")
            .map(|e| e.payload["text"].as_str().unwrap().len())
            .sum();
        assert_ne!(thinking, 0);
        assert!(thinking <= MAX_TURN_THINKING_BYTES, "{thinking}");
        let count = |kind: &str| turn.events.iter().filter(|e| e.kind == kind).count();
        assert_eq!(count("thinking_end"), 1);
        assert_eq!(count("tool_call"), steps);
        assert_eq!(count("text_delta"), 1);
        assert_eq!(turn.state, "done");
    }

    #[test]
    fn stored_diffs_are_bounded() {
        let big = FileChange {
            path: "big.txt".into(),
            status: "modified",
            added: 1,
            removed: 1,
            diff: "z".repeat(MAX_DIFF_BYTES * 2),
            ..FileChange::default()
        };
        let stored = stored_changes(&std::iter::repeat_n(big, 40).collect::<Vec<_>>());
        let total: usize = stored
            .as_array()
            .unwrap()
            .iter()
            .map(|f| f["diff"].as_str().unwrap().len())
            .sum();
        assert!(total <= MAX_CHANGES_BYTES);
        assert_eq!(stored[0]["added"], 1);
        assert_eq!(stored[39]["diff"], "", "past the budget: counts only");
    }

    /// A reopened turn shows a binary, command-made row as it was live:
    /// sizes and the command survive storage; a text row carries neither.
    #[test]
    fn stored_changes_keep_sizes_and_the_command() {
        let binary = FileChange {
            path: "report.docx".into(),
            status: "modified",
            binary: true,
            size_before: Some(1_200_000),
            size_after: Some(1_400_000),
            command: Some("make report".into()),
            ..FileChange::default()
        };
        let text = FileChange {
            path: "a.txt".into(),
            status: "modified",
            added: 1,
            diff: "+x\n".into(),
            ..FileChange::default()
        };
        let stored = stored_changes(&[binary, text]);
        assert_eq!(stored[0]["binary"], true);
        assert_eq!(stored[0]["size_before"], 1_200_000);
        assert_eq!(stored[0]["size_after"], 1_400_000);
        assert_eq!(stored[0]["command"], "make report");
        assert!(stored[1].get("binary").is_none() && stored[1].get("command").is_none());
    }

    #[test]
    fn take_back_records_survive_a_reopen_and_are_per_owner() {
        let dir = tempfile::tempdir().unwrap();
        let record = TakeBackRecord {
            conversation_uuid: "c0ffee00-0000-4000-8000-000000000001".into(),
            owner: owner(1),
            workspace_id: "w1".into(),
            project_id: guid(1),
            title: Some("Fix the login test".into()),
            created_at: 10,
            noticed: None,
            phase: None,
        };
        {
            let store = HistoryStore::open(dir.path()).unwrap();
            store.take_back_put(&record).unwrap();
            store
                .take_back_noticed(&record.conversation_uuid, "failed:e1")
                .unwrap();
            store
                .take_back_phase(&record.conversation_uuid, Some("reclaimed"))
                .unwrap();
        }
        // The app started again: the record is still there.
        let store = HistoryStore::open(dir.path()).unwrap();
        let kept = store.take_back_records(&owner(1)).unwrap();
        assert_eq!(kept.len(), 1);
        assert_eq!(kept[0].title.as_deref(), Some("Fix the login test"));
        assert_eq!(kept[0].noticed.as_deref(), Some("failed:e1"));
        assert_eq!(kept[0].phase.as_deref(), Some("reclaimed"));
        assert!(store.take_back_records(&owner(2)).unwrap().is_empty());
        store.take_back_delete(&record.conversation_uuid).unwrap();
        assert!(store.take_back_records(&owner(1)).unwrap().is_empty());
    }

    /// ADR-0068: a store of the previous version (schema 7, old number ids) opens. The first
    /// start clears the thread history and the file is usable at once.
    #[test]
    fn a_store_of_the_previous_version_opens_and_is_cleared() {
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("ai.elitea.desktop");
        {
            let store = Arc::new(HistoryStore::open(&dir).unwrap());
            play(&store, new_turn(owner(1), "t1", "42"));
            store
                .thread_skill_pin(&owner(1), "w1", "42", pin(guid(5)), 5)
                .unwrap();
            store
                .set_thread_respects_agents_md(&owner(1), "w1", "42", false)
                .unwrap();
            store.flush();
            // The file as the previous version left it: schema 7, a number as the project.
            store
                .with("previous version", |c| {
                    c.execute_batch(
                        "UPDATE thread_skill_pins SET project_id = '7', skill_id = '12'; \
                         PRAGMA user_version = 7;",
                    )
                })
                .unwrap();
        }
        let store = Arc::new(HistoryStore::open(&dir).unwrap());
        let version: i64 = store
            .with("v", |c| {
                c.query_row("PRAGMA user_version", [], |r| r.get(0))
            })
            .unwrap();
        assert_eq!(version, SCHEMA_VERSION);
        assert!(store.thread(&owner(1), "w1", "42").unwrap().is_empty());
        assert!(
            store
                .thread_skill_pins(&owner(1), "w1", "42")
                .unwrap()
                .is_empty()
        );
        assert!(
            store
                .thread_respects_agents_md(&owner(1), "w1", "42")
                .unwrap()
        );
        // It works as a new file: a GUID is stored and read back unchanged.
        store
            .thread_skill_pin(&owner(1), "w1", "42", pin(guid(5)), 5)
            .unwrap();
        let held = store.thread_skill_pins(&owner(1), "w1", "42").unwrap();
        assert_eq!(held, vec![pin(guid(5))]);
        let text: String = store
            .with("text", |c| {
                c.query_row("SELECT skill_id FROM thread_skill_pins", [], |r| r.get(0))
            })
            .unwrap();
        assert_eq!(text, guid_text(5));
    }

    #[test]
    fn a_version_4_history_is_cleared_and_keeps_its_take_back_table() {
        let dir = tempfile::tempdir().unwrap();
        {
            let store = HistoryStore::open(dir.path()).unwrap();
            store
                .with("downgrade", |c| {
                    c.execute_batch("DROP TABLE take_back_threads; PRAGMA user_version = 4;")
                })
                .unwrap();
        }
        let store = HistoryStore::open(dir.path()).unwrap();
        let version: i64 = store
            .with("v", |c| {
                c.query_row("PRAGMA user_version", [], |r| r.get(0))
            })
            .unwrap();
        assert_eq!(version, SCHEMA_VERSION);
        assert!(store.take_back_records(&owner(1)).unwrap().is_empty());
    }

    #[cfg(unix)]
    #[test]
    fn the_directory_and_database_are_owner_only() {
        use std::os::unix::fs::PermissionsExt as _;
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("ai.elitea.desktop");
        fs::create_dir_all(&dir).unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o755)).unwrap();
        let store = Arc::new(HistoryStore::open(&dir).unwrap());
        play(&store, new_turn(owner(1), "t1", "42"));
        let mode = |p: &Path| fs::metadata(p).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode(&dir), 0o700);
        assert_eq!(mode(store.path()), 0o600);
        let wal = dir.join(format!("{FILE_NAME}-wal"));
        if wal.exists() {
            assert_eq!(mode(&wal), 0o600);
        }
        let version: i64 = store
            .with("v", |c| {
                c.query_row("PRAGMA user_version", [], |r| r.get(0))
            })
            .unwrap();
        assert_eq!(version, SCHEMA_VERSION);
        let journal: String = store
            .with("j", |c| {
                c.query_row("PRAGMA journal_mode", [], |r| r.get(0))
            })
            .unwrap();
        assert_eq!(journal, "wal");
    }

    #[cfg(unix)]
    #[test]
    fn a_database_others_can_read_or_a_symlink_is_refused() {
        use std::os::unix::fs::PermissionsExt as _;
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("app");
        drop(HistoryStore::open(&dir).unwrap());
        fs::set_permissions(dir.join(FILE_NAME), fs::Permissions::from_mode(0o644)).unwrap();
        let error = HistoryStore::open(&dir).err().unwrap();
        assert!(error.to_string().contains("other users"), "{error}");

        let linked = root.path().join("linked");
        fs::create_dir_all(&linked).unwrap();
        let target = root.path().join("elsewhere.sqlite");
        fs::write(&target, "").unwrap();
        std::os::unix::fs::symlink(&target, linked.join(FILE_NAME)).unwrap();
        let error = HistoryStore::open(&linked).err().unwrap();
        assert!(error.to_string().contains("symbolic link"), "{error}");
    }

    #[test]
    fn a_newer_schema_is_not_touched() {
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("app");
        let store = HistoryStore::open(&dir).unwrap();
        store
            .with("bump", |c| c.execute_batch("PRAGMA user_version = 99;"))
            .unwrap();
        drop(store);
        let error = HistoryStore::open(&dir).err().unwrap();
        assert!(error.to_string().contains("newer version"), "{error}");
    }

    #[test]
    fn a_turn_without_a_store_still_reaches_the_window() {
        let window = Arc::new(VecEmitter::default());
        let tap = TurnTap::new(window.clone(), None);
        tap.activate(new_turn(owner(1), "t1", "42"));
        tap.emit(event("t1", 0, "status", json!({"phase": "running"})));
        assert_eq!(window.kinds(), ["status"]);
    }

    #[test]
    fn opening_the_store_again_keeps_its_rows() {
        let (_root, store) = store();
        play(&store, new_turn(owner(1), "t1", "42"));
        let dir: PathBuf = store.path().parent().unwrap().to_owned();
        drop(store);
        let again = HistoryStore::open(&dir).unwrap();
        assert_eq!(again.thread(&owner(1), "w1", "42").unwrap().len(), 1);
        assert!(
            again
                .with("x", |c| c
                    .query_row("SELECT 1 FROM turns WHERE turn_id = 't1'", [], |r| r
                        .get::<_, i64>(0))
                    .optional())
                .unwrap()
                .is_some()
        );
    }

    fn pin(skill_id: SkillId) -> ThreadSkillPin {
        ThreadSkillPin {
            project_id: guid(7),
            skill_id,
        }
    }

    #[test]
    fn a_pin_is_kept_in_order_once_and_bounded() {
        let (_root, store) = store();
        let me = owner(1);
        assert!(store.thread_skill_pins(&me, "w1", "42").unwrap().is_empty());
        for id in [3_u128, 1, 2] {
            assert_eq!(
                store
                    .thread_skill_pin(&me, "w1", "42", pin(guid(id)), 3)
                    .unwrap(),
                PinOutcome::Pinned
            );
        }
        assert_eq!(
            store
                .thread_skill_pin(&me, "w1", "42", pin(guid(1)), 3)
                .unwrap(),
            PinOutcome::Already,
            "a skill is pinned once, even at the bound"
        );
        assert_eq!(
            store
                .thread_skill_pin(&me, "w1", "42", pin(guid(9)), 3)
                .unwrap(),
            PinOutcome::Full
        );
        let held: Vec<SkillId> = store
            .thread_skill_pins(&me, "w1", "42")
            .unwrap()
            .iter()
            .map(|held| held.skill_id)
            .collect();
        assert_eq!(held, vec![guid(3), guid(1), guid(2)], "oldest first");
        assert!(store.thread_skill_unpin(&me, "w1", "42", guid(1)).unwrap());
        assert!(!store.thread_skill_unpin(&me, "w1", "42", guid(1)).unwrap());
        assert_eq!(store.thread_skill_pins(&me, "w1", "42").unwrap().len(), 2);
    }

    #[test]
    fn a_skill_id_is_pinned_per_project() {
        let (_root, store) = store();
        let me = owner(1);
        let other = ThreadSkillPin {
            project_id: guid(8),
            skill_id: guid(12),
        };
        assert_eq!(
            store
                .thread_skill_pin(&me, "w1", "42", pin(guid(12)), 5)
                .unwrap(),
            PinOutcome::Pinned
        );
        // Skill 12 of another project is another skill, and its own bound.
        assert_eq!(
            store.thread_skill_pin(&me, "w1", "42", other, 1).unwrap(),
            PinOutcome::Pinned
        );
        assert_eq!(
            store.thread_skill_pins(&me, "w1", "42").unwrap(),
            vec![pin(guid(12)), other]
        );
    }

    #[test]
    fn pins_belong_to_one_account_workspace_and_thread() {
        let (_root, store) = store();
        store
            .thread_skill_pin(&owner(1), "w1", "42", pin(guid(1)), 5)
            .unwrap();
        assert!(
            store
                .thread_skill_pins(&owner(2), "w1", "42")
                .unwrap()
                .is_empty()
        );
        assert!(
            store
                .thread_skill_pins(&owner(1), "w2", "42")
                .unwrap()
                .is_empty()
        );
        assert!(
            store
                .thread_skill_pins(&owner(1), "w1", "43")
                .unwrap()
                .is_empty()
        );
    }

    #[test]
    fn a_pin_follows_the_thread_under_its_id_and_its_uuid() {
        let (_root, store) = store();
        let me = owner(1);
        // Pinned by id before any turn, read by the UUID the turns know it by.
        store
            .thread_skill_pin(&me, "w1", "42", pin(guid(5)), 5)
            .unwrap();
        play(&store, new_turn(me.clone(), "t1", "42"));
        let by_uuid = store.thread_skill_pins(&me, "w1", "uuid-42").unwrap();
        assert_eq!(by_uuid, vec![pin(guid(5))]);
        // Unpinning by the other spelling removes it.
        assert!(
            store
                .thread_skill_unpin(&me, "w1", "uuid-42", guid(5))
                .unwrap()
        );
        assert!(store.thread_skill_pins(&me, "w1", "42").unwrap().is_empty());
    }

    #[test]
    fn forgetting_a_thread_or_a_workspace_forgets_its_pins() {
        let (_root, store) = store();
        let me = owner(1);
        play(&store, new_turn(me.clone(), "t1", "42"));
        store
            .thread_skill_pin(&me, "w1", "42", pin(guid(5)), 5)
            .unwrap();
        store
            .thread_skill_pin(&me, "w1", "43", pin(guid(6)), 5)
            .unwrap();
        store.delete_thread(&me, "w1", "42").unwrap();
        assert!(store.thread_skill_pins(&me, "w1", "42").unwrap().is_empty());
        assert_eq!(
            store.thread_skill_pins(&me, "w1", "43").unwrap(),
            vec![pin(guid(6))]
        );
        store.delete_workspace("w1").unwrap();
        assert!(store.thread_skill_pins(&me, "w1", "43").unwrap().is_empty());
    }

    #[test]
    fn respect_agents_md_is_on_by_default_kept_per_thread_and_survives_a_reopen() {
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("ai.elitea.desktop");
        let me = owner(1);
        {
            let store = HistoryStore::open(&dir).unwrap();
            assert!(store.thread_respects_agents_md(&me, "w1", "42").unwrap());
            store
                .set_thread_respects_agents_md(&me, "w1", "42", false)
                .unwrap();
            assert!(!store.thread_respects_agents_md(&me, "w1", "42").unwrap());
            // Another thread, workspace or account keeps the default.
            assert!(store.thread_respects_agents_md(&me, "w1", "43").unwrap());
            assert!(store.thread_respects_agents_md(&me, "w2", "42").unwrap());
            assert!(
                store
                    .thread_respects_agents_md(&owner(2), "w1", "42")
                    .unwrap()
            );
        }
        // An app restart reopens the same file: the thread keeps its choice.
        let store = HistoryStore::open(&dir).unwrap();
        assert!(!store.thread_respects_agents_md(&me, "w1", "42").unwrap());
        store
            .set_thread_respects_agents_md(&me, "w1", "42", true)
            .unwrap();
        assert!(store.thread_respects_agents_md(&me, "w1", "42").unwrap());
    }

    #[test]
    fn respect_agents_md_follows_the_thread_its_fork_and_its_deletion() {
        let (_root, store) = store();
        let me = owner(1);
        // Set by id before any turn, read by the UUID the turns know it by.
        store
            .set_thread_respects_agents_md(&me, "w1", "42", false)
            .unwrap();
        play(&store, new_turn(me.clone(), "t1", "42"));
        assert!(
            !store
                .thread_respects_agents_md(&me, "w1", "uuid-42")
                .unwrap()
        );
        // Turned back on by the other spelling: both read on.
        store
            .set_thread_respects_agents_md(&me, "w1", "uuid-42", true)
            .unwrap();
        assert!(store.thread_respects_agents_md(&me, "w1", "42").unwrap());
        store
            .set_thread_respects_agents_md(&me, "w1", "42", false)
            .unwrap();
        // A fork keeps the source's choice.
        let none = HashSet::new();
        let unmapped = HashMap::new();
        store
            .copy_thread(
                &me,
                "w1",
                "uuid-42",
                target("50", "uuid-50", &unmapped),
                None,
                &none,
            )
            .unwrap();
        assert!(!store.thread_respects_agents_md(&me, "w1", "50").unwrap());
        // Forgetting the thread forgets it; the workspace's removal too.
        store.delete_thread(&me, "w1", "42").unwrap();
        assert!(store.thread_respects_agents_md(&me, "w1", "42").unwrap());
        store.delete_workspace("w1").unwrap();
        assert!(store.thread_respects_agents_md(&me, "w1", "50").unwrap());
    }

    #[test]
    fn a_schema_six_file_is_cleared_and_its_settings_table_works() {
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("ai.elitea.desktop");
        drop(HistoryStore::open(&dir).unwrap());
        let conn = rusqlite::Connection::open(dir.join(FILE_NAME)).unwrap();
        conn.execute_batch("DROP TABLE thread_settings; PRAGMA user_version = 6;")
            .unwrap();
        drop(conn);
        let store = HistoryStore::open(&dir).unwrap();
        store
            .set_thread_respects_agents_md(&owner(1), "w1", "42", false)
            .unwrap();
        assert!(
            !store
                .thread_respects_agents_md(&owner(1), "w1", "42")
                .unwrap()
        );
    }

    #[test]
    fn a_schema_five_file_is_cleared_and_its_pins_table_works() {
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("ai.elitea.desktop");
        drop(HistoryStore::open(&dir).unwrap());
        let conn = rusqlite::Connection::open(dir.join(FILE_NAME)).unwrap();
        conn.execute_batch("DROP TABLE thread_skill_pins; PRAGMA user_version = 5;")
            .unwrap();
        drop(conn);
        let store = HistoryStore::open(&dir).unwrap();
        store
            .thread_skill_pin(&owner(1), "w1", "42", pin(guid(1)), 5)
            .unwrap();
        assert_eq!(
            store
                .thread_skill_pins(&owner(1), "w1", "42")
                .unwrap()
                .len(),
            1
        );
    }
}
