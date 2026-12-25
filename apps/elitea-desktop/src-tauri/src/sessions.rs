//! The local agent's conversation memory: `sessions.sqlite` in the app data
//! directory (next to `threads.sqlite`), behind the runtime's
//! [`elitea_agent_runtime::host::StateStore`] (ADR-0029, "Desktop: SQLite").
//!
//! A local turn used to start from an empty model context. Now a Local work
//! thread is one adk **session**: every turn reopens it, the runner folds its
//! events (user and assistant messages, tool calls and their results, in
//! order) into the model request, and appends the new turn's events to it.
//! The session outlives the app.
//!
//! **The server conversation stays canonical.** This store is a cache and an
//! accelerator: when it has nothing for a thread (a new device, wiped data,
//! a trimmed head, a take-back that brought the cloud's turns, a refused
//! commit, a looser `path_deny` now gone) the session is rebuilt from the
//! server (`d0/turn.rs` and `seed.rs`). Every path can rebuild.
//!
//! * [`session_key`]: `sha256(deployment origin ‖ user id ‖ conversation
//!   UUID)`. Never the workspace and never the numeric conversation id:
//!   another account or deployment never reads another's session.
//! * On disk an event is the adk [`Event`] as plain `serde_json` (no
//!   `preserve_order`, no D0-local type), so the runtime's own history
//!   projection can adopt the rows unchanged.
//! * Bounds: a tool response is cut at [`MAX_TOOL_RESPONSE_BYTES`] (the cap
//!   the server keeps); a session holds at most [`MAX_SESSION_BYTES`], past
//!   which the oldest WHOLE invocations go (never half of a call/response
//!   pair) and the session is marked for re-seeding. The session state the
//!   dropped events built stays: one event with no content, at the head,
//!   carries it. A re-seed keeps the keys its caller names (the thread's
//!   model choice, `d0/session.rs`).
//! * The session remembers the `path_deny` fingerprint its tool responses
//!   were read under. A different one drops those response bodies (messages
//!   stay) and marks the session for re-seeding without bodies: content read
//!   under a looser policy does not survive the change.
//! * A cancelled turn leaves nothing ([`SessionStore::finish_turn`]); a turn
//!   the server refused marks the session for re-seeding, and a turn that
//!   never finished (a crash) is dropped when the session is next opened.
//! * The file gives its freed space back to the OS: it is kept under
//!   incremental vacuum ([`ensure_incremental_vacuum`], applied at open and
//!   independent of the schema version), and the Doctor's `sessions.vacuum`
//!   ([`SessionStore::reclaim`]) folds it down when the file has grown
//!   ahead of its sessions.
//!
//! One thread owns the SQLite connection ([`SessionStore`] is an actor):
//! the turn path awaits a reply and never blocks a runtime worker on SQLite,
//! and every read sees every earlier write.
//!
//! Protection, on Unix, exactly as `threads.sqlite`: `0700` directory,
//! database created `0600` before SQLite opens it (it gives `-wal`/`-shm` the
//! same mode), opened without following a symlink, and a file that is a
//! symlink, not regular, another user's or group/world-accessible is refused
//! (the app then runs without it; turns still run, seeded from the server,
//! and a warning is logged). Contents are never logged.
//!
//! Schema (`PRAGMA user_version` = [`SCHEMA_VERSION`], WAL journal):
//!
//! ```sql
//! sessions (session_key TEXT PRIMARY KEY, deployment TEXT, user_id TEXT,
//!           project_id TEXT /* GUID */, conversation_uuid TEXT, thread_nonce BLOB,
//!           seeded_from_server INTEGER /* 0|1 */, server_cursor TEXT NULL,
//!           created_at INTEGER, updated_at INTEGER, bytes INTEGER,
//!           policy_fp TEXT /* sha256 of path_deny */)
//! events   (session_key TEXT REFERENCES sessions ON DELETE CASCADE, seq INTEGER,
//!           turn_execution_id TEXT, executed_by TEXT /* desktop|cloud_executor */,
//!           response_message_id TEXT NULL, invocation_id TEXT, author TEXT,
//!           event TEXT /* adk Event JSON */, bytes INTEGER,
//!           PRIMARY KEY (session_key, seq)) WITHOUT ROWID
//! seed_skips (session_key TEXT PRIMARY KEY,
//!             group_ids TEXT /* JSON array of message-group ids */)
//! ```
//!
//! `seed_skips` (schema 2) holds the server's message groups a re-seed
//! leaves out: the cloud turns after the one a partial take-back stopped at
//! (#1187), which the server still holds but the thread never took back.
//!
//! `server_cursor` is the conversation's message-group COUNT when the
//! session last agreed with the server (the conversation detail every turn
//! already reads carries it): a later turn that reads a different count
//! (another device or the cloud wrote, or a message was deleted) re-seeds.

use elitea_object_ids::{MessageId, ParticipantId, ProjectId, UserId};
use std::collections::HashMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::mpsc::{Receiver, RecvTimeoutError, Sender, TryRecvError};
use std::sync::{Arc, Mutex, RwLock};
use std::time::Duration;

use adk_core::{Event, Part};
use adk_graph::{Checkpointer, MemoryCheckpointer};
use adk_session::{
    AppendEventRequest, CreateRequest, DeleteRequest, Events, GetRequest, ListRequest, Session,
    SessionService, State, state_utils,
};
use async_trait::async_trait;
use chrono::{DateTime, TimeZone as _, Utc};
use elitea_agent_runtime::host::StateStore;
use rusqlite::{Connection, OpenFlags, OptionalExtension as _, Transaction, params};
use serde::Serialize;
use serde_json::Value;
use sha2::{Digest as _, Sha256};

use crate::credentials_file::{create_private_dir, create_private_file};
use crate::error::HostError;
use crate::history::{inspect_private, move_files_aside};

pub const FILE_NAME: &str = "sessions.sqlite";
/// `PRAGMA user_version` of the schema this build writes.
pub const SCHEMA_VERSION: i64 = 3;
/// What one session may hold in all (event JSON bytes).
pub const MAX_SESSION_BYTES: i64 = 32 * 1024 * 1024;
/// How long a store may be idle before it folds its WAL into the database
/// (`wal_checkpoint(TRUNCATE)`): the `-wal` file otherwise keeps the turn's
/// bytes on disk long after the turn is written.
pub const WAL_IDLE_CHECKPOINT: Duration = Duration::from_secs(30);
/// A tool response is stored cut at this many bytes: the cap the server
/// keeps for a step's output (`d0/recorder.rs` `MAX_TOOL_OUTPUT`).
pub const MAX_TOOL_RESPONSE_BYTES: usize = 64 * 1024;
/// The adk app name and user id of every desktop session (the key, not
/// these, tells sessions apart).
pub const APP_NAME: &str = "elitea-desktop";
pub const ADK_USER: &str = "local";
pub const EXECUTED_BY_DESKTOP: &str = "desktop";
pub const EXECUTED_BY_CLOUD: &str = "cloud_executor";
/// What replaces a tool response whose body must not outlive its policy.
pub const WITHHELD_BODY: &str =
    "[output withheld: the path policy changed since this was read; re-run or re-read]";
const BINARY_NOTE: &str = "[binary content not kept]";

const SCHEMA: &str = "
CREATE TABLE sessions (
    session_key TEXT PRIMARY KEY NOT NULL,
    deployment TEXT NOT NULL,
    user_id TEXT NOT NULL,
    project_id TEXT NOT NULL,
    conversation_uuid TEXT NOT NULL,
    thread_nonce BLOB NOT NULL,
    seeded_from_server INTEGER NOT NULL DEFAULT 0,
    server_cursor TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    bytes INTEGER NOT NULL DEFAULT 0,
    policy_fp TEXT NOT NULL DEFAULT ''
);
CREATE TABLE events (
    session_key TEXT NOT NULL REFERENCES sessions (session_key) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    turn_execution_id TEXT NOT NULL,
    executed_by TEXT NOT NULL,
    response_message_id TEXT,
    invocation_id TEXT,
    author TEXT,
    event TEXT NOT NULL,
    bytes INTEGER NOT NULL,
    PRIMARY KEY (session_key, seq)
) WITHOUT ROWID;
CREATE INDEX events_by_turn ON events (session_key, turn_execution_id);
CREATE TABLE seed_skips (
    session_key TEXT PRIMARY KEY NOT NULL,
    group_ids TEXT NOT NULL
);
";

/// A store of schema 1 or 2 (before the ids were GUIDs, ADR-0068) is dropped and made new: its
/// sessions are keyed by conversations whose ids are gone, and each holds the project as an old
/// number. The server rebuilds a session from the conversation at the next turn (seeding), so
/// nothing is lost but the local copy. The tables go in one step.
const CLEAR_BEFORE_GUIDS: &str = "
BEGIN;
DROP TABLE IF EXISTS seed_skips;
DROP TABLE IF EXISTS events;
DROP TABLE IF EXISTS sessions;
";

fn read_skips(conn: &Connection, key: &str) -> rusqlite::Result<Vec<MessageId>> {
    let text: Option<String> = conn
        .query_row(
            "SELECT group_ids FROM seed_skips WHERE session_key = ?1",
            params![key],
            |row| row.get(0),
        )
        .optional()?;
    Ok(text
        .and_then(|text| serde_json::from_str(&text).ok())
        .unwrap_or_default())
}

fn storage(what: &str, error: &rusqlite::Error) -> HostError {
    HostError::Storage(format!("{what}: {error}"))
}

fn now_ms() -> i64 {
    Utc::now().timestamp_millis()
}

/// Whose session it is: the deployment, the user there, and the
/// conversation. The project is kept for the record, not the key.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SessionIdentity {
    /// The deployment origin, no trailing slash.
    pub deployment: String,
    pub user_id: UserId,
    pub project_id: ProjectId,
    /// The conversation's UUID, lowercase.
    pub conversation_uuid: String,
    /// The agent participant that reads the thread, in a thread with
    /// several agents (ADR-0050 decision 7f): each agent has a session of
    /// its own, seeded with itself as the reader. `None`: the thread's one
    /// session.
    pub reader: Option<ParticipantId>,
}

impl SessionIdentity {
    #[must_use]
    pub fn key(&self) -> String {
        match self.reader {
            None => session_key(&self.deployment, self.user_id, &self.conversation_uuid),
            Some(reader) => reader_session_key(
                &self.deployment,
                self.user_id,
                &self.conversation_uuid,
                reader,
            ),
        }
    }
}

/// The session key of one agent's reading of a thread with several agents:
/// the conversation's key, a separator byte none of the parts holds, and the
/// agent participant's id; never a thread's one key.
#[must_use]
pub fn reader_session_key(
    deployment: &str,
    user_id: UserId,
    conversation_uuid: &str,
    reader: ParticipantId,
) -> String {
    let mut hash = Sha256::new();
    hash.update(deployment.trim_end_matches('/').as_bytes());
    hash.update([0]);
    hash.update(user_id.to_string().as_bytes());
    hash.update([0]);
    hash.update(conversation_uuid.to_ascii_lowercase().as_bytes());
    hash.update([1]);
    hash.update(reader.to_string().as_bytes());
    lower_hex(&hash.finalize())
}

/// `sha256(deployment ‖ user id ‖ conversation UUID)` in hex. The parts are
/// separated by a byte none of them holds, so no two triples share a key.
#[must_use]
pub fn session_key(deployment: &str, user_id: UserId, conversation_uuid: &str) -> String {
    let mut hash = Sha256::new();
    hash.update(deployment.trim_end_matches('/').as_bytes());
    hash.update([0]);
    hash.update(user_id.to_string().as_bytes());
    hash.update([0]);
    hash.update(conversation_uuid.to_ascii_lowercase().as_bytes());
    lower_hex(&hash.finalize())
}

/// Lowercase hex of a digest: sha2 0.11 digests no longer implement `LowerHex`.
fn lower_hex(bytes: &[u8]) -> String {
    bytes.iter().map(|byte| format!("{byte:02x}")).collect()
}

/// What a session's tool responses were read under: a digest of `path_deny`
/// (order and repeats do not matter).
#[must_use]
pub fn policy_fingerprint(path_deny: &[String]) -> String {
    let mut sorted: Vec<&str> = path_deny.iter().map(String::as_str).collect();
    sorted.sort_unstable();
    sorted.dedup();
    let mut hash = Sha256::new();
    for pattern in sorted {
        hash.update(pattern.as_bytes());
        hash.update([0]);
    }
    lower_hex(&hash.finalize())
}

/// One event to store, with what the row records about it.
#[derive(Clone, Debug)]
pub struct NewEvent {
    pub turn_execution_id: String,
    pub executed_by: &'static str,
    pub response_message_id: Option<String>,
    pub event: Event,
}

/// A thread's framing nonce (#1227): 128 random bits drawn when the session
/// is created and again whenever it is re-seeded from the server, kept only
/// in this store. Every turn of the thread frames its untrusted blocks under
/// it (`d0/framing.rs`), so the system prompt stays byte-identical from turn
/// to turn and the provider's prompt cache keeps it. Never logged: `Debug`
/// does not print it.
#[derive(Clone, PartialEq, Eq)]
pub struct ThreadNonce([u8; 16]);

impl ThreadNonce {
    /// A fresh one.
    #[must_use]
    pub fn fresh() -> Self {
        Self(rand::random())
    }

    /// The stored bytes, when they are a usable nonce (16 bytes, not all
    /// zero: a row the adk `create` path made holds a zero placeholder).
    fn from_stored(bytes: &[u8]) -> Option<Self> {
        let bytes: [u8; 16] = bytes.try_into().ok()?;
        (bytes != [0; 16]).then_some(Self(bytes))
    }

    /// As the framing writes it: 32 lowercase hex digits.
    #[must_use]
    pub fn hex(&self) -> String {
        self.0.iter().map(|byte| format!("{byte:02x}")).collect()
    }
}

impl std::fmt::Debug for ThreadNonce {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("ThreadNonce(..)")
    }
}

/// What opening a session found.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SessionState {
    /// The session agrees with the server as of `server_cursor`.
    pub seeded_from_server: bool,
    pub server_cursor: Option<String>,
    pub events: usize,
    /// The `path_deny` fingerprint differed: the tool-response bodies were
    /// dropped and the re-seed must not bring them back.
    pub bodies_dropped: bool,
    /// The thread's framing nonce (a re-seed draws another: [`SessionStore::seed`]).
    pub nonce: ThreadNonce,
}

/// `session_info`'s answer.
#[derive(Clone, Debug, Serialize, PartialEq, Eq)]
pub struct SessionInfo {
    pub turns: u64,
    pub bytes: u64,
    pub seeded_from_server: bool,
}

/// How a turn ended, for its session.
#[derive(Clone, Debug)]
pub enum TurnOutcome {
    /// The server saved the turn: its events are the server's now too.
    Committed {
        response_message_id: String,
        /// The conversation's group count after the commit, when known.
        cursor: Option<String>,
    },
    /// Cancelled: nothing of it was saved, so nothing of it stays.
    Cancelled,
    /// The server refused or never confirmed the commit: the events stay,
    /// the session is re-seeded before its next turn.
    Refused,
}

type Job = Box<dyn FnOnce(&mut Connection) + Send + 'static>;

/// The turns running now, by session key: one per session.
#[derive(Default)]
struct Active(Mutex<HashMap<String, String>>);

impl Active {
    fn lock(&self) -> std::sync::MutexGuard<'_, HashMap<String, String>> {
        self.0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }
}

/// A turn's claim on its session; released on drop.
pub struct TurnScope {
    active: Arc<Active>,
    key: String,
    execution_id: String,
}

impl Drop for TurnScope {
    fn drop(&mut self) {
        let mut active = self.active.lock();
        if active.get(&self.key) == Some(&self.execution_id) {
            active.remove(&self.key);
        }
    }
}

impl TurnScope {
    /// The server created the turn: tag its events with the execution's id.
    pub fn retag(&mut self, execution_id: &str) {
        let mut active = self.active.lock();
        if active.get(&self.key) == Some(&self.execution_id) {
            active.insert(self.key.clone(), execution_id.to_owned());
        }
        self.execution_id = execution_id.to_owned();
    }
}

/// The connection's thread and the queue to it.
struct Writing {
    sender: Sender<Job>,
    thread: std::thread::JoinHandle<()>,
}

pub struct SessionStore {
    dir: PathBuf,
    path: PathBuf,
    sender: RwLock<Option<Sender<Job>>>,
    thread: Mutex<Option<std::thread::JoinHandle<()>>>,
    active: Arc<Active>,
    /// The idle WAL checkpoint interval (a reclaim's restart keeps it).
    idle_checkpoint: Duration,
}

fn open_connection(path: &Path) -> Result<Connection, HostError> {
    let conn =
        Connection::open_with_flags(path, OpenFlags::default() | OpenFlags::SQLITE_OPEN_NOFOLLOW)
            .map_err(|e| storage("could not open the session store", &e))?;
    conn.busy_timeout(Duration::from_secs(5))
        .map_err(|e| storage("could not configure the session store", &e))?;
    conn.pragma_update(None, "journal_mode", "WAL")
        .map_err(|e| storage("could not configure the session store", &e))?;
    conn.pragma_update(None, "synchronous", "NORMAL")
        .map_err(|e| storage("could not configure the session store", &e))?;
    conn.pragma_update(None, "foreign_keys", "ON")
        .map_err(|e| storage("could not configure the session store", &e))?;
    Ok(conn)
}

fn migrate(conn: &Connection) -> Result<(), HostError> {
    let version: i64 = conn
        .query_row("PRAGMA user_version", [], |row| row.get(0))
        .map_err(|e| storage("could not read the session store", &e))?;
    match version {
        0 => conn
            .execute_batch(&format!(
                "BEGIN; {SCHEMA} PRAGMA user_version = {SCHEMA_VERSION}; COMMIT;"
            ))
            .map_err(|e| storage("could not create the session store", &e)),
        1 | 2 => conn
            .execute_batch(&format!(
                "{CLEAR_BEFORE_GUIDS} {SCHEMA} PRAGMA user_version = {SCHEMA_VERSION}; COMMIT;"
            ))
            .map_err(|e| storage("could not upgrade the session store", &e)),
        SCHEMA_VERSION => Ok(()),
        newer => Err(HostError::Storage(format!(
            "the session store was written by a newer version of the app (schema {newer})"
        ))),
    }
}

/// Open the database at `path` (created owner-only first) and start the
/// thread that owns its connection.
fn start(path: &Path) -> Result<Writing, HostError> {
    start_at(path, WAL_IDLE_CHECKPOINT)
}

/// [`start`] with the interval of the idle WAL checkpoint named: tests run
/// it short so the checkpoint does not wait the full [`WAL_IDLE_CHECKPOINT`].
fn start_at(path: &Path, idle_checkpoint: Duration) -> Result<Writing, HostError> {
    // Created owner-only BEFORE SQLite opens it, so it is never wider.
    match create_private_file(path) {
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => {}
        Err(e) => return Err(HostError::Storage(e.to_string())),
    }
    for sidecar in ["-wal", "-shm"] {
        inspect_private(
            &path.with_file_name(format!("{FILE_NAME}{sidecar}")),
            "the session store",
        )?;
    }
    let conn = open_connection(path)?;
    migrate(&conn)?;
    ensure_incremental_vacuum(&conn, "the session store");
    let (sender, receiver) = std::sync::mpsc::channel::<Job>();
    let thread = std::thread::Builder::new()
        .name("session-store".into())
        .spawn(move || run_jobs(conn, &receiver, idle_checkpoint))
        .map_err(|e| HostError::Storage(format!("could not start the session store: {e}")))?;
    Ok(Writing { sender, thread })
}

fn run_jobs(mut conn: Connection, receiver: &Receiver<Job>, idle_checkpoint: Duration) {
    let mut jobs: u64 = 0;
    // A job ran since the last checkpoint: an idle store with nothing new
    // sleeps instead of checkpointing every interval.
    let mut dirty = false;
    // What the store does for itself, a step at a time while no call waits.
    let mut upkeep = Upkeep::planned(&conn);
    loop {
        let waiting = match receiver.try_recv() {
            Ok(job) => Some(job),
            Err(TryRecvError::Empty) if upkeep.step(&mut conn) => {
                dirty = true;
                continue;
            }
            // Nothing to do, or the queue closed: `recv_timeout` says which.
            Err(_) => None,
        };
        let job = match waiting.map_or_else(|| receiver.recv_timeout(idle_checkpoint), Ok) {
            Ok(job) => job,
            Err(RecvTimeoutError::Timeout) => {
                // Idle for a while: fold the WAL into the database, so the
                // `-wal` file does not hold the turn's bytes on disk while
                // the app sits open.
                if dirty {
                    checkpoint_wal(&conn);
                    dirty = false;
                }
                continue;
            }
            Err(RecvTimeoutError::Disconnected) => break,
        };
        job(&mut conn);
        jobs += 1;
        dirty = true;
        // Incremental vacuum: the pages a trim freed would
        // otherwise stay in the file's free space, and the store would only
        // grow.
        if jobs.is_multiple_of(64)
            && let Err(error) = conn.pragma_update(None, "incremental_vacuum", 0)
        {
            log::warn!("the session store could not vacuum: {error}");
        }
    }
    // The queue closed: fold the WAL into the database before the file may
    // be moved or read by another process (the Doctor).
    checkpoint_wal(&conn);
}

/// Fold the WAL into the database, truncating the `-wal` file; log a
/// warning when it could not (the store then closes without it).
fn checkpoint_wal(conn: &Connection) {
    if let Err(error) = conn.execute_batch("PRAGMA wal_checkpoint(TRUNCATE);") {
        log::warn!("the session store could not be checkpointed: {error}");
    }
}

fn closed() -> HostError {
    HostError::Storage(format!(
        "the session store is closed; restart {}",
        crate::brand::product()
    ))
}

/// `PRAGMA auto_vacuum` of a file under incremental vacuum.
const INCREMENTAL: i64 = 2;
/// The largest file [`ensure_incremental_vacuum`] switches at open (its
/// one `VACUUM` stays well under a second); a larger one waits for the
/// Doctor's shrink.
pub const AUTO_SWITCH_MAX_BYTES: u64 = 64 * 1024 * 1024;
/// A file this large and half free pages is worth a shrink.
pub const SHRINK_MIN_BYTES: u64 = 100 * 1024 * 1024;

/// Put the database on `conn` under incremental vacuum, so the pages a trim
/// or a delete frees can go back to the OS (`PRAGMA incremental_vacuum`).
/// A file created without it (every file before this mode, and a new file:
/// opening it in WAL mode writes its header first) only switches over
/// through a full `VACUUM`, which runs here once. It is best effort: a
/// `VACUUM` that fails (the disk is full, another process is mid-write
/// past the busy timeout) is logged and the store opens as it was; the next
/// open tries again. It never touches `user_version`, so an older build
/// still opens the file. A file larger than [`AUTO_SWITCH_MAX_BYTES`] is
/// left as it is, so a launch never waits on a long `VACUUM`: the Doctor
/// offers its shrink ([`DbSpace::shrink_advised`]), which switches it.
pub(crate) fn ensure_incremental_vacuum(conn: &Connection, what: &str) {
    match conn.query_row("PRAGMA auto_vacuum", [], |row| row.get::<_, i64>(0)) {
        Ok(INCREMENTAL) => return,
        Ok(_) => {}
        Err(error) => {
            log::warn!("{what} could not read its vacuum mode: {error}");
            return;
        }
    }
    let bytes = conn
        .query_row(
            "SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()",
            [],
            |row| row.get::<_, i64>(0),
        )
        .map_or(u64::MAX, |bytes| u64::try_from(bytes).unwrap_or(0));
    if bytes > AUTO_SWITCH_MAX_BYTES {
        log::info!(
            "{what} holds {bytes} bytes, too many to vacuum at launch; the Doctor offers the shrink"
        );
        return;
    }
    let started = std::time::Instant::now();
    let switched = conn
        .pragma_update(None, "auto_vacuum", "INCREMENTAL")
        .and_then(|()| conn.execute_batch("VACUUM"));
    match switched {
        Ok(()) => log::info!(
            "{what} now gives freed space back (vacuumed in {:?})",
            started.elapsed()
        ),
        Err(error) => log::warn!(
            "{what} could not switch to incremental vacuum; it opens as it was and tries again next time: {error}"
        ),
    }
}

/// `VACUUM` the database in `dir` while no connection of this process holds
/// it: the file's free space returns to the OS, and a file not yet under
/// incremental vacuum takes it with it. The bytes it held before.
/// A missing database holds nothing.
///
/// # Errors
///
/// The file refused the vacuum (it is not a database, or the disk could
/// not be written).
pub fn reclaim_database(dir: &Path, file_name: &str) -> Result<u64, HostError> {
    let path = canonical_dir(dir).join(file_name);
    let before = fs::symlink_metadata(&path)
        .map(|meta| meta.len())
        .unwrap_or_default();
    if before == 0 {
        return Ok(before);
    }
    let conn = Connection::open_with_flags(
        &path,
        OpenFlags::default() | OpenFlags::SQLITE_OPEN_NOFOLLOW,
    )
    .map_err(|e| storage("could not open the database", &e))?;
    conn.busy_timeout(Duration::from_secs(5))
        .map_err(|e| storage("could not open the database", &e))?;
    conn.execute_batch(
        "PRAGMA wal_checkpoint(TRUNCATE); PRAGMA auto_vacuum = INCREMENTAL; VACUUM;",
    )
    .map_err(|e| storage("could not reclaim the database", &e))?;
    Ok(before)
}

/// `dir` canonical, as [`SessionStore::open`] makes it: the no-follow open
/// then refuses a symlinked FILE, not a symlink higher up (macOS's `/var`
/// is one). As given when it cannot be resolved (the open then fails).
fn canonical_dir(dir: &Path) -> PathBuf {
    fs::canonicalize(dir).unwrap_or_else(|_| dir.to_path_buf())
}

/// What a store file holds, for the Doctor's space checks.
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct DbSpace {
    /// The file's size on disk.
    pub bytes: u64,
    /// The share of its pages that are free (`0.0..=1.0`).
    pub free_fraction: f64,
    /// Under incremental vacuum: freed pages go back on their own.
    pub incremental: bool,
}

impl DbSpace {
    /// The one rule both Doctor checks use to offer a shrink: a file of at
    /// least [`SHRINK_MIN_BYTES`] with half or more of it free pages, or a
    /// file too large to switch at open ([`AUTO_SWITCH_MAX_BYTES`]) that is
    /// not yet under incremental vacuum (the shrink switches it).
    #[must_use]
    pub fn shrink_advised(&self) -> bool {
        (self.bytes >= SHRINK_MIN_BYTES && self.free_fraction >= 0.5)
            || (!self.incremental && self.bytes > AUTO_SWITCH_MAX_BYTES)
    }
}

/// What the SQLite database at `dir/file_name` holds ([`DbSpace`]). All
/// zero when the file is missing, not a database, empty, or the query
/// fails. Opened read-only through a no-follow connection, separate from
/// the store's own.
pub fn database_space(dir: &Path, file_name: &str) -> DbSpace {
    let path = canonical_dir(dir).join(file_name);
    let bytes = fs::symlink_metadata(&path)
        .map(|meta| meta.len())
        .unwrap_or_default();
    let Ok(conn) = Connection::open_with_flags(
        &path,
        OpenFlags::SQLITE_OPEN_READ_ONLY | OpenFlags::SQLITE_OPEN_NOFOLLOW,
    ) else {
        return DbSpace::default();
    };
    let read = |pragma: &str| conn.query_row(pragma, [], |row| row.get::<_, i64>(0));
    match (
        read("PRAGMA page_count"),
        read("PRAGMA freelist_count"),
        read("PRAGMA auto_vacuum"),
    ) {
        (Ok(pages), Ok(free), Ok(mode)) if pages > 0 => DbSpace {
            bytes,
            free_fraction: free as f64 / pages as f64,
            incremental: mode == INCREMENTAL,
        },
        _ => DbSpace::default(),
    }
}

impl SessionStore {
    /// Open (or create) `sessions.sqlite` in `dir` and start its thread.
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
        // Canonical, so the no-follow open refuses a symlinked FILE, not a
        // symlink higher up (macOS's `/var` is one).
        let dir = fs::canonicalize(dir).map_err(|e| HostError::Storage(e.to_string()))?;
        let path = dir.join(FILE_NAME);
        inspect_private(&path, "the session store")?;
        let writing = start_at(&path, idle_checkpoint)?;
        Ok(Self {
            dir,
            path,
            sender: RwLock::new(Some(writing.sender)),
            thread: Mutex::new(Some(writing.thread)),
            active: Arc::new(Active::default()),
            idle_checkpoint,
        })
    }

    #[must_use]
    pub fn path(&self) -> &Path {
        &self.path
    }

    fn submit(&self, job: Job) -> Result<(), HostError> {
        let sender = self
            .sender
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        sender
            .as_ref()
            .ok_or_else(closed)?
            .send(job)
            .map_err(|_| closed())
    }

    /// Run `work` on the connection's thread and wait for its answer
    /// without holding a runtime worker.
    async fn call<T: Send + 'static>(
        &self,
        what: &'static str,
        work: impl FnOnce(&mut Connection) -> rusqlite::Result<T> + Send + 'static,
    ) -> Result<T, HostError> {
        let (reply, answer) = tokio::sync::oneshot::channel();
        self.submit(Box::new(move |conn| {
            let _ = reply.send(work(conn).map_err(|e| storage(what, &e)));
        }))?;
        answer.await.map_err(|_| closed())?
    }

    /// [`Self::call`] for a thread that may block (not an async worker).
    fn call_blocking<T: Send + 'static>(
        &self,
        what: &'static str,
        work: impl FnOnce(&mut Connection) -> rusqlite::Result<T> + Send + 'static,
    ) -> Result<T, HostError> {
        let (reply, answer) = std::sync::mpsc::channel();
        self.submit(Box::new(move |conn| {
            let _ = reply.send(work(conn).map_err(|e| storage(what, &e)));
        }))?;
        answer.recv().map_err(|_| closed())?
    }

    /// Stop the thread (its queue drains first) and checkpoint.
    fn close(&self) {
        drop(
            self.sender
                .write()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .take(),
        );
        let thread = self
            .thread
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .take();
        if let Some(thread) = thread
            && thread.join().is_err()
        {
            log::warn!("the session store's thread panicked");
        }
    }

    /// The Doctor's repair: close the store, move `sessions.sqlite` with its
    /// `-wal` and `-shm` TOGETHER into a new directory beside it
    /// (`sessions.sqlite.broken-…/`), then start a fresh, empty store. The
    /// directory it moved them to. Sessions are a cache: the conversations
    /// on the server rebuild them.
    ///
    /// # Errors
    ///
    /// The files could not be moved (the store is then reopened on them), or
    /// the fresh store could not be started (it stays closed until restart).
    pub fn move_aside(&self) -> Result<PathBuf, HostError> {
        self.close();
        let moved = move_files_aside(&self.dir, FILE_NAME, &session_files(&self.dir));
        let started = start(&self.path);
        let writing = match (&moved, started) {
            (_, Ok(writing)) => writing,
            (Err(_), Err(_)) => return moved,
            (Ok(aside), Err(error)) => {
                return Err(HostError::Storage(format!(
                    "moved to {}, but a new session store could not start ({error}); restart {}",
                    aside.display(),
                    crate::brand::product()
                )));
            }
        };
        *self
            .sender
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(writing.sender);
        *self
            .thread
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(writing.thread);
        let aside = moved?;
        log::warn!(
            "diagnostics: moved the session store aside to {}",
            aside.display()
        );
        Ok(aside)
    }

    /// Give the file's free space back to the OS (the Doctor's
    /// `sessions.vacuum`): the store is a cache the server conversation
    /// rebuilds, and trims free pages it cannot reclaim on its own, so the
    /// file would only grow. Close it, `VACUUM` it and reopen it. The bytes
    /// the file held before (how much could be given back).
    ///
    /// # Errors
    ///
    /// The file could not be vacuumed (the store is then reopened on it), or
    /// the reopened store could not start (it stays closed until restart).
    pub fn reclaim(&self) -> Result<u64, HostError> {
        self.close();
        let before = reclaim_database(&self.dir, FILE_NAME).map_err(|e| {
            log::warn!("the session store could not be reclaimed: {e}");
            e
        });
        let started = start_at(&self.path, self.idle_checkpoint);
        let writing = match (&before, started) {
            (_, Ok(writing)) => writing,
            (Err(_), Err(_)) => return before,
            (Ok(_), Err(error)) => {
                return Err(HostError::Storage(format!(
                    "a new session store could not start after reclaim ({error}); restart {}",
                    crate::brand::product()
                )));
            }
        };
        *self
            .sender
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(writing.sender);
        *self
            .thread
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(writing.thread);
        let before = before?;
        log::warn!("diagnostics: reclaimed the session store (it held {before} bytes)");
        Ok(before)
    }

    /// Open the session of `identity` for a turn: created when missing,
    /// re-keyed to `policy_fp` (a different `path_deny` drops the tool
    /// responses' bodies and marks the session for re-seeding), and cleared
    /// of what an earlier turn left unfinished (a crash). Never touches a
    /// session a running turn holds.
    ///
    /// # Errors
    ///
    /// The store could not be read or written.
    pub async fn open_session(
        &self,
        identity: &SessionIdentity,
        policy_fp: &str,
    ) -> Result<SessionState, HostError> {
        let identity = identity.clone();
        let fp = policy_fp.to_owned();
        let key = identity.key();
        let busy = self.active.lock().contains_key(&key);
        self.call("could not open the session", move |conn| {
            let tx = conn.transaction()?;
            let row: Option<(i64, Option<String>, String, Vec<u8>)> = tx
                .query_row(
                    "SELECT seeded_from_server, server_cursor, policy_fp, thread_nonce
                     FROM sessions WHERE session_key = ?1",
                    params![key],
                    |row| Ok((row.get(0)?, row.get(1)?, row.get(2)?, row.get(3)?)),
                )
                .optional()?;
            let state = if let Some((seeded, cursor, stored_fp, stored_nonce)) = row {
                if !busy {
                    // An earlier turn that never ended (no answer id).
                    tx.execute(
                        "DELETE FROM events
                         WHERE session_key = ?1 AND response_message_id IS NULL",
                        params![key],
                    )?;
                }
                // Before this turn trims by size.
                if !busy {
                    drop_request_snapshots(&tx, &key)?;
                }
                let changed = stored_fp != fp;
                if changed {
                    withhold_bodies(&tx, &key)?;
                    tx.execute(
                        "UPDATE sessions SET policy_fp = ?2, seeded_from_server = 0,
                             server_cursor = NULL WHERE session_key = ?1",
                        params![key, fp],
                    )?;
                }
                refresh_bytes(&tx, &key)?;
                let events: i64 = tx.query_row(
                    "SELECT COUNT(*) FROM events WHERE session_key = ?1",
                    params![key],
                    |row| row.get(0),
                )?;
                let nonce = match ThreadNonce::from_stored(&stored_nonce) {
                    Some(nonce) => nonce,
                    None => {
                        let nonce = ThreadNonce::fresh();
                        tx.execute(
                            "UPDATE sessions SET thread_nonce = ?2 WHERE session_key = ?1",
                            params![key, nonce.0.to_vec()],
                        )?;
                        nonce
                    }
                };
                SessionState {
                    seeded_from_server: seeded != 0 && !changed,
                    server_cursor: if changed { None } else { cursor },
                    events: usize::try_from(events).unwrap_or_default(),
                    bodies_dropped: changed,
                    nonce,
                }
            } else {
                let nonce = ThreadNonce::fresh();
                tx.execute(
                    "INSERT INTO sessions (session_key, deployment, user_id, project_id,
                         conversation_uuid, thread_nonce, seeded_from_server, created_at,
                         updated_at, policy_fp)
                     VALUES (?1, ?2, ?3, ?4, ?5, ?6, 0, ?7, ?7, ?8)",
                    params![
                        key,
                        identity.deployment,
                        identity.user_id.to_string(),
                        identity.project_id.to_string(),
                        identity.conversation_uuid,
                        nonce.0.to_vec(),
                        now_ms(),
                        fp
                    ],
                )?;
                SessionState {
                    seeded_from_server: false,
                    server_cursor: None,
                    events: 0,
                    bodies_dropped: false,
                    nonce,
                }
            };
            tx.commit()?;
            Ok(state)
        })
        .await
    }

    /// Replace the session's events with `events` (the server's transcript,
    /// folded) and mark it seeded as of `cursor`. The session state under
    /// the keys in `carry` (the thread's own settings, which the server's
    /// transcript does not hold) stays as the replaced events left it.
    /// A re-seed draws the thread a new framing nonce, which it returns: the
    /// rebuilt history starts a new prompt prefix anyway.
    ///
    /// # Errors
    ///
    /// The store could not be written.
    pub async fn seed(
        &self,
        key: &str,
        events: Vec<NewEvent>,
        cursor: Option<String>,
        carry: &'static [&'static str],
    ) -> Result<ThreadNonce, HostError> {
        let key = key.to_owned();
        let nonce = ThreadNonce::fresh();
        let stored = nonce.0.to_vec();
        self.call("could not seed the session", move |conn| {
            let tx = conn.transaction()?;
            let mut carried = Carried::default();
            if !carry.is_empty() {
                let rows: Vec<String> = tx
                    .prepare("SELECT event FROM events WHERE session_key = ?1 ORDER BY seq")?
                    .query_map(params![key], |row| row.get(0))?
                    .collect::<rusqlite::Result<_>>()?;
                carried.fold(&rows);
                carried
                    .state
                    .retain(|name, _| carry.contains(&name.as_str()));
            }
            tx.execute("DELETE FROM events WHERE session_key = ?1", params![key])?;
            carry_state(&tx, &key, 0, carried)?;
            for (index, new) in events.into_iter().enumerate() {
                insert_event(&tx, &key, i64::try_from(index + 1).unwrap_or(i64::MAX), new)?;
            }
            trim(&tx, &key)?;
            tx.execute(
                "UPDATE sessions SET seeded_from_server = 1, server_cursor = ?2, updated_at = ?3,
                     thread_nonce = ?4
                 WHERE session_key = ?1",
                params![key, cursor, now_ms(), stored],
            )?;
            refresh_bytes(&tx, &key)?;
            tx.commit()
        })
        .await?;
        Ok(nonce)
    }

    /// Mark the session of this conversation for re-seeding (a take-back
    /// brought the cloud's turns). No session is not an error.
    ///
    /// # Errors
    ///
    /// The store could not be written.
    pub async fn mark_reseed(
        &self,
        deployment: &str,
        user_id: UserId,
        conversation_uuid: &str,
    ) -> Result<bool, HostError> {
        let key = session_key(deployment, user_id, conversation_uuid);
        let (deployment, conversation) = (
            deployment.trim_end_matches('/').to_owned(),
            conversation_uuid.to_ascii_lowercase(),
        );
        // Every agent's session of the conversation too (ADR-0050
        // decision 7f): each reads what the server holds again.
        self.call("could not mark the session", move |conn| {
            let changed = conn.execute(
                "UPDATE sessions SET seeded_from_server = 0, server_cursor = NULL
                 WHERE session_key = ?1
                    OR (rtrim(deployment, '/') = ?2 AND user_id = ?3 AND lower(conversation_uuid) = ?4)",
                params![key, deployment, user_id.to_string(), conversation],
            )?;
            Ok(changed > 0)
        })
        .await
    }

    /// Leave the server's message groups `group_ids` out of every later
    /// seed of this conversation's session (added to any already left
    /// out): the cloud turns after the one a partial take-back stopped at.
    /// Kept whether or not the session exists yet.
    ///
    /// # Errors
    ///
    /// The store could not be written.
    pub async fn skip_on_seed(
        &self,
        deployment: &str,
        user_id: UserId,
        conversation_uuid: &str,
        group_ids: Vec<MessageId>,
    ) -> Result<(), HostError> {
        let key = session_key(deployment, user_id, conversation_uuid);
        self.call("could not keep the seed boundary", move |conn| {
            let tx = conn.transaction()?;
            let mut ids = read_skips(&tx, &key)?;
            ids.extend(group_ids);
            ids.sort_unstable();
            ids.dedup();
            let text = serde_json::to_string(&ids).unwrap_or_else(|_| "[]".into());
            tx.execute(
                "INSERT INTO seed_skips (session_key, group_ids) VALUES (?1, ?2)
                 ON CONFLICT (session_key) DO UPDATE SET group_ids = excluded.group_ids",
                params![key, text],
            )?;
            tx.commit()
        })
        .await
    }

    /// Seed the message groups `group_ids` again (taken out of what
    /// [`Self::skip_on_seed`] left out): the remaining cloud turns were
    /// taken back after all.
    ///
    /// # Errors
    ///
    /// The store could not be written.
    pub async fn unskip_on_seed(
        &self,
        deployment: &str,
        user_id: UserId,
        conversation_uuid: &str,
        group_ids: Vec<MessageId>,
    ) -> Result<(), HostError> {
        let key = session_key(deployment, user_id, conversation_uuid);
        self.call("could not keep the seed boundary", move |conn| {
            let tx = conn.transaction()?;
            let mut ids = read_skips(&tx, &key)?;
            ids.retain(|id| !group_ids.contains(id));
            if ids.is_empty() {
                tx.execute(
                    "DELETE FROM seed_skips WHERE session_key = ?1",
                    params![key],
                )?;
            } else {
                let text = serde_json::to_string(&ids).unwrap_or_else(|_| "[]".into());
                tx.execute(
                    "UPDATE seed_skips SET group_ids = ?2 WHERE session_key = ?1",
                    params![key, text],
                )?;
            }
            tx.commit()
        })
        .await
    }

    /// The message groups a seed of session `key` leaves out
    /// ([`Self::skip_on_seed`]).
    ///
    /// # Errors
    ///
    /// The store could not be read.
    pub async fn seed_skips(&self, key: &str) -> Result<Vec<MessageId>, HostError> {
        let key = key.to_owned();
        self.call("could not read the seed boundary", move |conn| {
            read_skips(conn, &key)
        })
        .await
    }

    /// Claim the session for one running turn; its events are tagged with
    /// `execution_id`. Refused while another turn holds the session.
    ///
    /// # Errors
    ///
    /// Another turn of the same conversation is running.
    pub fn begin_turn(&self, key: &str, execution_id: &str) -> Result<TurnScope, HostError> {
        let mut active = self.active.lock();
        if active.contains_key(key) {
            return Err(HostError::Internal(
                "another turn of this conversation is running".into(),
            ));
        }
        active.insert(key.to_owned(), execution_id.to_owned());
        drop(active);
        Ok(TurnScope {
            active: self.active.clone(),
            key: key.to_owned(),
            execution_id: execution_id.to_owned(),
        })
    }

    /// Settle a turn's events: see [`TurnOutcome`].
    ///
    /// # Errors
    ///
    /// The store could not be written.
    pub async fn finish_turn(
        &self,
        key: &str,
        execution_id: &str,
        outcome: TurnOutcome,
    ) -> Result<(), HostError> {
        let key = key.to_owned();
        let execution_id = execution_id.to_owned();
        self.call("could not settle the turn in its session", move |conn| {
            let tx = conn.transaction()?;
            match outcome {
                TurnOutcome::Committed {
                    response_message_id,
                    cursor,
                } => {
                    tx.execute(
                        "UPDATE events SET response_message_id = ?3
                         WHERE session_key = ?1 AND turn_execution_id = ?2",
                        params![key, execution_id, response_message_id],
                    )?;
                    let trimmed = trim(&tx, &key)?;
                    tx.execute(
                        "UPDATE sessions SET server_cursor = ?2, updated_at = ?3,
                             seeded_from_server = CASE WHEN ?4 THEN 0 ELSE seeded_from_server END
                         WHERE session_key = ?1",
                        params![key, cursor, now_ms(), trimmed],
                    )?;
                }
                TurnOutcome::Cancelled => {
                    tx.execute(
                        "DELETE FROM events WHERE session_key = ?1 AND turn_execution_id = ?2",
                        params![key, execution_id],
                    )?;
                }
                TurnOutcome::Refused => {
                    tx.execute(
                        "UPDATE sessions SET seeded_from_server = 0, server_cursor = NULL
                         WHERE session_key = ?1",
                        params![key],
                    )?;
                }
            }
            refresh_bytes(&tx, &key)?;
            tx.commit()
        })
        .await
    }

    /// Append a compaction marker made between turns (the idle compaction,
    /// `d0/idle.rs`) to the session's last committed turn: tagged with that
    /// turn's execution and answer id, so it is settled like the turn's own
    /// events (a reopen keeps it, a trim drops it with its turn). `false`,
    /// and nothing written, when a turn holds the session now or its last
    /// event is not a committed turn's (a turn still being settled).
    ///
    /// # Errors
    ///
    /// The store could not be written.
    pub async fn append_marker(&self, key: &str, marker: Event) -> Result<bool, HostError> {
        if self.active.lock().contains_key(key) {
            return Ok(false);
        }
        let key = key.to_owned();
        let active = self.active.clone();
        self.call("could not append to the session", move |conn| {
            let tx = conn.transaction()?;
            // Checked again with the write: a turn that claimed the session
            // meanwhile wins.
            if active.lock().contains_key(&key) {
                return Ok(false);
            }
            let last: Option<(i64, String, String, Option<String>)> = tx
                .query_row(
                    "SELECT seq, turn_execution_id, executed_by, response_message_id
                     FROM events WHERE session_key = ?1 ORDER BY seq DESC LIMIT 1",
                    params![key],
                    |row| Ok((row.get(0)?, row.get(1)?, row.get(2)?, row.get(3)?)),
                )
                .optional()?;
            let Some((seq, execution_id, executed_by, Some(response_message_id))) = last else {
                return Ok(false);
            };
            let event = bounded(marker);
            let json = serde_json::to_string(&event)
                .map_err(|e| rusqlite::Error::ToSqlConversionFailure(Box::new(e)))?;
            tx.execute(
                "INSERT INTO events (session_key, seq, turn_execution_id, executed_by,
                     response_message_id, invocation_id, author, event, bytes)
                 VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)",
                params![
                    key,
                    seq + 1,
                    execution_id,
                    executed_by,
                    response_message_id,
                    event.invocation_id,
                    event.author,
                    json,
                    i64::try_from(json.len()).unwrap_or(i64::MAX),
                ],
            )?;
            refresh_bytes(&tx, &key)?;
            tx.execute(
                "UPDATE sessions SET updated_at = ?2 WHERE session_key = ?1",
                params![key, now_ms()],
            )?;
            tx.commit()?;
            Ok(true)
        })
        .await
    }

    /// Forget one conversation's session.
    ///
    /// # Errors
    ///
    /// The store could not be written.
    pub async fn delete_conversation(
        &self,
        deployment: &str,
        user_id: UserId,
        conversation_uuid: &str,
    ) -> Result<bool, HostError> {
        let key = session_key(deployment, user_id, conversation_uuid);
        let (deployment, conversation) = (
            deployment.trim_end_matches('/').to_owned(),
            conversation_uuid.to_ascii_lowercase(),
        );
        // Every agent's session of the conversation too (ADR-0050
        // decision 7f).
        self.call("could not delete the session", move |conn| {
            conn.execute(
                "DELETE FROM seed_skips WHERE session_key = ?1",
                params![key],
            )?;
            Ok(conn.execute(
                "DELETE FROM sessions WHERE session_key = ?1
                    OR (rtrim(deployment, '/') = ?2 AND user_id = ?3 AND lower(conversation_uuid) = ?4)",
                params![key, deployment, user_id.to_string(), conversation],
            )? > 0)
        })
        .await
    }

    /// Forget every session (a wipe). A blocking call.
    ///
    /// # Errors
    ///
    /// The store could not be written.
    pub fn delete_all(&self) -> Result<usize, HostError> {
        self.call_blocking("could not delete the sessions", |conn| {
            conn.execute("DELETE FROM seed_skips", [])?;
            conn.execute("DELETE FROM sessions", [])
        })
    }

    /// What `session_info` answers for a conversation; `None` without one.
    ///
    /// # Errors
    ///
    /// The store could not be read.
    pub async fn info(
        &self,
        deployment: &str,
        user_id: UserId,
        conversation_uuid: &str,
    ) -> Result<Option<SessionInfo>, HostError> {
        let key = session_key(deployment, user_id, conversation_uuid);
        let (deployment, conversation) = (
            deployment.trim_end_matches('/').to_owned(),
            conversation_uuid.to_ascii_lowercase(),
        );
        // The thread's one session, or, in a thread with several agents
        // (ADR-0050 decision 7f), every agent's session of it summed: one
        // conversation's size and turns, whichever agent read them.
        self.call("could not read the session", move |conn| {
            conn.query_row(
                "WITH matched AS (
                     SELECT session_key, seeded_from_server, bytes FROM sessions
                     WHERE session_key = ?1
                        OR (rtrim(deployment, '/') = ?2 AND user_id = ?3 AND lower(conversation_uuid) = ?4)
                 )
                 SELECT COUNT(*), COALESCE(MIN(seeded_from_server), 0), COALESCE(SUM(bytes), 0),
                        (SELECT COUNT(DISTINCT e.turn_execution_id) FROM events e
                         WHERE e.session_key IN (SELECT session_key FROM matched))
                 FROM matched",
                params![key, deployment, user_id.to_string(), conversation],
                |row| {
                    if row.get::<_, i64>(0)? == 0 {
                        return Ok(None);
                    }
                    Ok(Some(SessionInfo {
                        seeded_from_server: row.get::<_, i64>(1)? != 0,
                        bytes: u64::try_from(row.get::<_, i64>(2)?).unwrap_or_default(),
                        turns: u64::try_from(row.get::<_, i64>(3)?).unwrap_or_default(),
                    }))
                },
            )
        })
        .await
    }

    /// The session's stored events, oldest first, with what each row
    /// records (what `session_info` summarises; tests read the rows).
    ///
    /// # Errors
    ///
    /// The store could not be read.
    #[cfg_attr(not(test), allow(dead_code))]
    pub async fn rows(&self, key: &str) -> Result<Vec<StoredRow>, HostError> {
        let key = key.to_owned();
        self.call("could not read the session", move |conn| {
            load_rows(conn, &key)
        })
        .await
    }
}

impl Drop for SessionStore {
    fn drop(&mut self) {
        self.close();
    }
}

/// The database and its sidecars, as they sit in `dir`.
#[must_use]
pub fn session_files(dir: &Path) -> Vec<PathBuf> {
    ["", "-wal", "-shm"]
        .iter()
        .map(|suffix| dir.join(format!("{FILE_NAME}{suffix}")))
        .collect()
}

/// One stored event with what its row records.
#[derive(Clone, Debug)]
#[cfg_attr(not(test), allow(dead_code))]
pub struct StoredRow {
    #[allow(dead_code)] // the row order; tests read the rows in it
    pub seq: i64,
    pub turn_execution_id: String,
    pub executed_by: String,
    pub response_message_id: Option<String>,
    pub invocation_id: String,
    pub event: Event,
}

fn load_rows(conn: &Connection, key: &str) -> rusqlite::Result<Vec<StoredRow>> {
    let mut statement = conn.prepare(
        "SELECT seq, turn_execution_id, executed_by, response_message_id,
                COALESCE(invocation_id, ''), event
         FROM events WHERE session_key = ?1 ORDER BY seq",
    )?;
    let rows = statement
        .query_map(params![key], |row| {
            Ok((
                row.get::<_, i64>(0)?,
                row.get::<_, String>(1)?,
                row.get::<_, String>(2)?,
                row.get::<_, Option<String>>(3)?,
                row.get::<_, String>(4)?,
                row.get::<_, String>(5)?,
            ))
        })?
        .collect::<rusqlite::Result<Vec<_>>>()?;
    Ok(rows
        .into_iter()
        .filter_map(
            |(seq, turn_execution_id, executed_by, response_message_id, invocation_id, text)| {
                // A row that no longer parses is skipped rather than failing
                // the whole session (the server re-seeds what is missing).
                match serde_json::from_str::<Event>(&text) {
                    Ok(event) => Some(StoredRow {
                        seq,
                        turn_execution_id,
                        executed_by,
                        response_message_id,
                        invocation_id,
                        event,
                    }),
                    Err(error) => {
                        log::warn!("a session event could not be read and was skipped: {error}");
                        None
                    }
                }
            },
        )
        .collect())
}

/// The `event_metadata` keys of the request snapshots an LLM agent can put
/// on its events.
const SNAPSHOT_KEYS: [&str; 2] = [
    "gcp.vertex.agent.llm_request",
    "gcp.vertex.agent.llm_response",
];

/// No row at or under this size holds a snapshot: one carries the whole
/// request, the system prompt and every tool's schema with it. Rows under it
/// are never read to look.
const SNAPSHOT_ROW_MIN_BYTES: i64 = 4 * 1024;

/// The covering index of the size sums: a row's `bytes` is stored after its
/// event, so without it every append and trim reads the whole session.
const SIZE_INDEX: &str = "
CREATE INDEX IF NOT EXISTS events_sizes ON events (session_key, bytes, invocation_id)";

/// The most live data the store rewrites by itself to give free space back
/// (a `VACUUM` costs by what is kept, not by the file's size). More waits for
/// the Doctor's shrink.
pub const AUTO_SHRINK_MAX_LIVE_BYTES: i64 = 256 * 1024 * 1024;

/// Take the request snapshots out of one session's rows, as an earlier build
/// stored them: each held the whole history before it (twice), which grew a
/// long thread's session with the square of its length, and past
/// [`MAX_SESSION_BYTES`] at once, so trims dropped the thread's memory. How
/// many rows changed.
fn drop_request_snapshots(tx: &Transaction<'_>, key: &str) -> rusqlite::Result<usize> {
    // A key's own quote is unescaped only where it is a key: the same text
    // inside a message or a tool result has `\\"` before it.
    let changed = tx.execute(
        "WITH cleaned AS MATERIALIZED (
             SELECT seq, json_remove(event, '$.llm_request',
                    '$.event_metadata.\"gcp.vertex.agent.llm_request\"',
                    '$.event_metadata.\"gcp.vertex.agent.llm_response\"') AS event
             FROM events
             WHERE session_key = ?1 AND bytes > ?2 AND json_valid(event)
                 AND (instr(event, '\"gcp.vertex.agent.llm_') > 0
                     OR json_type(event, '$.llm_request') = 'text'))
         UPDATE events SET event = cleaned.event,
             bytes = length(CAST(cleaned.event AS BLOB))
         FROM cleaned WHERE events.session_key = ?1 AND events.seq = cleaned.seq",
        params![key, SNAPSHOT_ROW_MIN_BYTES],
    )?;
    if changed > 0 {
        refresh_bytes(tx, key)?;
    }
    Ok(changed)
}

/// One step of the store's upkeep: small enough that a call never waits long
/// behind it.
enum UpkeepStep {
    SizeIndex,
    Session(String),
    Shrink,
}

/// The steps left of this opening's upkeep: the size index, then each
/// session's old snapshots, then the free space they leave. Best effort: a
/// step that fails is logged, and the next opening plans them all again.
struct Upkeep(std::collections::VecDeque<UpkeepStep>);

impl Upkeep {
    fn planned(conn: &Connection) -> Self {
        let sessions = conn
            .prepare("SELECT session_key FROM sessions ORDER BY updated_at DESC")
            .and_then(|mut statement| {
                statement
                    .query_map([], |row| row.get(0))?
                    .collect::<rusqlite::Result<Vec<String>>>()
            })
            .unwrap_or_else(|error| {
                log::warn!("the session store could not list its sessions: {error}");
                Vec::new()
            });
        let steps = std::iter::once(UpkeepStep::SizeIndex)
            .chain(sessions.into_iter().map(UpkeepStep::Session))
            .chain(std::iter::once(UpkeepStep::Shrink));
        Self(steps.collect())
    }

    /// Do the next step; `false` when none is left.
    fn step(&mut self, conn: &mut Connection) -> bool {
        let Some(step) = self.0.pop_front() else {
            return false;
        };
        let done = match step {
            UpkeepStep::SizeIndex => conn.execute_batch(SIZE_INDEX),
            UpkeepStep::Session(key) => conn.transaction().and_then(|tx| {
                drop_request_snapshots(&tx, &key)?;
                tx.commit()
            }),
            UpkeepStep::Shrink => {
                shrink_if_cheap(conn, SHRINK_MIN_BYTES, AUTO_SHRINK_MAX_LIVE_BYTES)
            }
        };
        if let Err(error) = done {
            log::warn!("the session store's upkeep step failed: {error}");
        }
        true
    }
}

/// Give the file's free space back when there is much of it (at least
/// `min_free` bytes and half the file) and little to rewrite (`max_live`),
/// switching the file to incremental vacuum on the way.
pub(crate) fn shrink_if_cheap(
    conn: &Connection,
    min_free: u64,
    max_live: i64,
) -> rusqlite::Result<()> {
    let (pages, free, page): (i64, i64, i64) = conn.query_row(
        "SELECT page_count, freelist_count, page_size
         FROM pragma_page_count(), pragma_freelist_count(), pragma_page_size()",
        [],
        |row| Ok((row.get(0)?, row.get(1)?, row.get(2)?)),
    )?;
    let free_bytes = u64::try_from(free.saturating_mul(page)).unwrap_or_default();
    let live_bytes = (pages - free).saturating_mul(page);
    if free_bytes < min_free || free.saturating_mul(2) < pages || live_bytes > max_live {
        return Ok(());
    }
    let started = std::time::Instant::now();
    conn.pragma_update(None, "auto_vacuum", "INCREMENTAL")?;
    conn.execute_batch("VACUUM")?;
    // In WAL mode the file itself shrinks at the checkpoint.
    checkpoint_wal(conn);
    log::info!(
        "the session store gave {free_bytes} free bytes back (in {:?})",
        started.elapsed()
    );
    Ok(())
}

/// A tool response cut at [`MAX_TOOL_RESPONSE_BYTES`], binary content
/// replaced by a note, no model request snapshot: what the store keeps of an
/// event.
#[must_use]
pub fn bounded(mut event: Event) -> Event {
    event.llm_request = None;
    for key in SNAPSHOT_KEYS {
        event.provider_metadata.remove(key);
    }
    if let Some(content) = event.llm_response.content.as_mut() {
        for part in &mut content.parts {
            match part {
                // What a `computer` call typed is never stored (ADR-0047
                // decision 9): only the model's request of this turn had
                // it; the stored call keeps its length.
                Part::FunctionCall { name, args, .. } => {
                    let recorded = crate::computer_tools::recorded_inputs(name, args, None);
                    if recorded != *args {
                        *args = recorded;
                    }
                }
                Part::FunctionResponse {
                    function_response, ..
                } => {
                    function_response.inline_data.clear();
                    function_response.file_data.clear();
                    // An image a tool returned (read_file, #1229) is kept
                    // for the run that read it, not in the store: its
                    // metadata stays, the bytes do not.
                    if let std::borrow::Cow::Owned(without) =
                        elitea_agent_runtime::image_result::without_image(
                            &function_response.response,
                        )
                    {
                        function_response.response = without;
                    }
                    let text = function_response.response.to_string();
                    if text.len() > MAX_TOOL_RESPONSE_BYTES {
                        let mut end = MAX_TOOL_RESPONSE_BYTES;
                        while !text.is_char_boundary(end) {
                            end -= 1;
                        }
                        function_response.response = Value::String(format!(
                            "{}…[truncated {} bytes; re-run or re-read]",
                            &text[..end],
                            text.len() - end
                        ));
                    }
                }
                Part::InlineData { .. } => {
                    *part = Part::Text {
                        text: BINARY_NOTE.to_owned(),
                    };
                }
                _ => {}
            }
        }
    }
    event
}

fn insert_event(tx: &Transaction<'_>, key: &str, seq: i64, new: NewEvent) -> rusqlite::Result<()> {
    let event = bounded(new.event);
    let json = serde_json::to_string(&event)
        .map_err(|e| rusqlite::Error::ToSqlConversionFailure(Box::new(e)))?;
    tx.execute(
        "INSERT INTO events (session_key, seq, turn_execution_id, executed_by,
             response_message_id, invocation_id, author, event, bytes)
         VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)",
        params![
            key,
            seq,
            new.turn_execution_id,
            new.executed_by,
            new.response_message_id,
            event.invocation_id,
            event.author,
            json,
            i64::try_from(json.len()).unwrap_or(i64::MAX),
        ],
    )?;
    Ok(())
}

fn refresh_bytes(tx: &Transaction<'_>, key: &str) -> rusqlite::Result<()> {
    tx.execute(
        "UPDATE sessions SET bytes =
             (SELECT COALESCE(SUM(bytes), 0) FROM events WHERE session_key = ?1)
         WHERE session_key = ?1",
        params![key],
    )?;
    Ok(())
}

/// Keep the session within [`MAX_SESSION_BYTES`]: the oldest whole
/// invocations go first (an invocation is a turn's events, so a call and its
/// response never part), and the newest always stays. Whether anything went.
/// The session state the dropped events built survives them
/// ([`carry_state`]).
fn trim(tx: &Transaction<'_>, key: &str) -> rusqlite::Result<bool> {
    trim_to(tx, key, MAX_SESSION_BYTES)
}

/// The `turn_execution_id` (and answer id) of the event that carries the
/// session state of events that went (`carry_state`).
pub const CARRIED_STATE_TURN: &str = "carried-state";

/// The session state some dropped events built, as it stood after the last
/// of them, and the author of the last one that set any of it.
#[derive(Default)]
struct Carried {
    state: HashMap<String, Value>,
    author: String,
}

impl Carried {
    /// `rows` (event JSON, in order) folded in.
    fn fold(&mut self, rows: &[String]) {
        for text in rows {
            let Ok(event) = serde_json::from_str::<Event>(text) else {
                continue;
            };
            let (_, _, session) = state_utils::extract_state_deltas(&event.actions.state_delta);
            if !session.is_empty() {
                self.state.extend(session);
                self.author = event.author;
            }
        }
    }
}

/// Insert, at `seq`, one event with no content whose delta is the state
/// `carried` holds (a key set to `null` is a cleared one: left out), so the
/// session's state stays what it was when the events that built it go.
/// Like the model choice's own event (`d0/session.rs` `keep_model_choice`)
/// no model request ever folds it; it is an invocation of its own, so a
/// later trim folds it again with whatever goes then.
fn carry_state(
    tx: &Transaction<'_>,
    key: &str,
    seq: i64,
    carried: Carried,
) -> rusqlite::Result<()> {
    let state: HashMap<String, Value> = carried
        .state
        .into_iter()
        .filter(|(_, value)| !value.is_null())
        .collect();
    if state.is_empty() {
        return Ok(());
    }
    let mut event = Event::new(format!("{CARRIED_STATE_TURN}-{}", uuid::Uuid::new_v4()));
    event.author = carried.author;
    event.actions.state_delta = state;
    insert_event(
        tx,
        key,
        seq,
        NewEvent {
            turn_execution_id: CARRIED_STATE_TURN.to_owned(),
            executed_by: EXECUTED_BY_DESKTOP,
            response_message_id: Some(CARRIED_STATE_TURN.to_owned()),
            event,
        },
    )
}

/// The event JSON of one trim group (`inv`, as [`trim_to`] names it), in
/// order.
fn group_rows(tx: &Transaction<'_>, key: &str, inv: &str) -> rusqlite::Result<Vec<String>> {
    tx.prepare(
        "SELECT event FROM events WHERE session_key = ?1
         AND COALESCE(NULLIF(invocation_id, ''), 'seq:' || seq) = ?2 ORDER BY seq",
    )?
    .query_map(params![key, inv], |row| row.get(0))?
    .collect()
}

/// [`trim`] against `limit` (tests use a small one).
pub(crate) fn trim_to(tx: &Transaction<'_>, key: &str, limit: i64) -> rusqlite::Result<bool> {
    let mut statement = tx.prepare(
        "SELECT COALESCE(NULLIF(invocation_id, ''), 'seq:' || seq) AS inv,
                SUM(bytes), MIN(seq)
         FROM events WHERE session_key = ?1
         GROUP BY inv ORDER BY MIN(seq)",
    )?;
    let groups = statement
        .query_map(params![key], |row| {
            Ok((
                row.get::<_, String>(0)?,
                row.get::<_, i64>(1)?,
                row.get::<_, i64>(2)?,
            ))
        })?
        .collect::<rusqlite::Result<Vec<_>>>()?;
    drop(statement);
    let mut total: i64 = groups.iter().map(|(_, bytes, _)| bytes).sum();
    // The first group holds the session's lowest seq: the carried state
    // takes it, ahead of every event that stays.
    let head = groups.first().map(|(_, _, seq)| *seq);
    let mut carried = Carried::default();
    let mut trimmed = false;
    let newest = groups.len().saturating_sub(1);
    for (index, (inv, bytes, _)) in groups.into_iter().enumerate() {
        if total <= limit || index >= newest {
            break;
        }
        carried.fold(&group_rows(tx, key, &inv)?);
        if let Some(seq) = inv.strip_prefix("seq:") {
            tx.execute(
                "DELETE FROM events WHERE session_key = ?1 AND seq = ?2
                 AND COALESCE(invocation_id, '') = ''",
                params![key, seq.parse::<i64>().unwrap_or(-1)],
            )?;
        } else {
            tx.execute(
                "DELETE FROM events WHERE session_key = ?1 AND invocation_id = ?2",
                params![key, inv],
            )?;
        }
        total -= bytes;
        trimmed = true;
    }
    if let (true, Some(seq)) = (trimmed, head) {
        carry_state(tx, key, seq, carried)?;
    }
    Ok(trimmed)
}

/// Replace every tool response's body in the session with [`WITHHELD_BODY`]
/// (messages and calls stay).
fn withhold_bodies(tx: &Transaction<'_>, key: &str) -> rusqlite::Result<()> {
    let mut statement = tx.prepare("SELECT seq, event FROM events WHERE session_key = ?1")?;
    let rows = statement
        .query_map(params![key], |row| {
            Ok((row.get::<_, i64>(0)?, row.get::<_, String>(1)?))
        })?
        .collect::<rusqlite::Result<Vec<_>>>()?;
    drop(statement);
    for (seq, text) in rows {
        let Ok(mut event) = serde_json::from_str::<Event>(&text) else {
            continue;
        };
        let mut changed = false;
        if let Some(content) = event.llm_response.content.as_mut() {
            for part in &mut content.parts {
                if let Part::FunctionResponse {
                    function_response, ..
                } = part
                {
                    function_response.response = Value::String(WITHHELD_BODY.to_owned());
                    function_response.inline_data.clear();
                    function_response.file_data.clear();
                    changed = true;
                }
            }
        }
        if changed {
            let json = serde_json::to_string(&event)
                .map_err(|e| rusqlite::Error::ToSqlConversionFailure(Box::new(e)))?;
            tx.execute(
                "UPDATE events SET event = ?3, bytes = ?4 WHERE session_key = ?1 AND seq = ?2",
                params![
                    key,
                    seq,
                    json,
                    i64::try_from(json.len()).unwrap_or(i64::MAX)
                ],
            )?;
        }
    }
    Ok(())
}

// ---------------------------------------------------------------------------
// The adk session service over the store
// ---------------------------------------------------------------------------

/// `adk_session::SessionService` over [`SessionStore`]: what the runner
/// reopens and appends to. `session_id` is the [`session_key`].
pub struct SqliteSessionService {
    store: Arc<SessionStore>,
}

fn adk_error(error: &HostError) -> adk_core::AdkError {
    adk_core::AdkError::session(error.to_string())
}

fn not_found(session_id: &str) -> adk_core::AdkError {
    adk_core::AdkError::not_found(
        adk_core::ErrorComponent::Session,
        "session.not_found",
        format!("session '{session_id}' was not found"),
    )
}

/// A session as the runner reads it.
struct StoredSession {
    id: String,
    app_name: String,
    user_id: String,
    state: HashMap<String, Value>,
    events: Vec<Event>,
    updated_at: DateTime<Utc>,
}

impl Session for StoredSession {
    fn id(&self) -> &str {
        &self.id
    }

    fn app_name(&self) -> &str {
        &self.app_name
    }

    fn user_id(&self) -> &str {
        &self.user_id
    }

    fn state(&self) -> &dyn State {
        self
    }

    fn events(&self) -> &dyn Events {
        self
    }

    fn last_update_time(&self) -> DateTime<Utc> {
        self.updated_at
    }
}

impl State for StoredSession {
    fn get(&self, key: &str) -> Option<Value> {
        self.state.get(key).cloned()
    }

    fn set(&mut self, key: String, value: Value) {
        if adk_core::validate_state_key(&key).is_ok() {
            self.state.insert(key, value);
        }
    }

    fn all(&self) -> HashMap<String, Value> {
        self.state.clone()
    }
}

impl Events for StoredSession {
    fn all(&self) -> Vec<Event> {
        self.events.clone()
    }

    fn len(&self) -> usize {
        self.events.len()
    }

    fn at(&self, index: usize) -> Option<&Event> {
        self.events.get(index)
    }
}

/// The session-tier state its events' deltas built (not stored apart: the
/// events are the truth, as `rewind` rebuilds it).
fn state_of(events: &[Event]) -> HashMap<String, Value> {
    let mut state = HashMap::new();
    for event in events {
        let (_, _, session) = state_utils::extract_state_deltas(&event.actions.state_delta);
        state.extend(session);
    }
    state
}

impl SqliteSessionService {
    async fn load(&self, key: &str) -> Result<Option<StoredSession>, adk_core::AdkError> {
        let key = key.to_owned();
        let loaded = self
            .store
            .call("could not read the session", move |conn| {
                let updated: Option<i64> = conn
                    .query_row(
                        "SELECT updated_at FROM sessions WHERE session_key = ?1",
                        params![key],
                        |row| row.get(0),
                    )
                    .optional()?;
                match updated {
                    None => Ok(None),
                    Some(updated) => Ok(Some((key.clone(), updated, load_rows(conn, &key)?))),
                }
            })
            .await
            .map_err(|e| adk_error(&e))?;
        Ok(loaded.map(|(key, updated, rows)| {
            let events: Vec<Event> = rows.into_iter().map(|row| row.event).collect();
            StoredSession {
                id: key,
                app_name: APP_NAME.to_owned(),
                user_id: ADK_USER.to_owned(),
                state: state_of(&events),
                events,
                updated_at: Utc
                    .timestamp_millis_opt(updated)
                    .single()
                    .unwrap_or_else(Utc::now),
            }
        }))
    }
}

#[async_trait]
impl SessionService for SqliteSessionService {
    /// An existing session is returned as it is (the host opens sessions
    /// with [`SessionStore::open_session`], which records whose they are).
    async fn create(&self, req: CreateRequest) -> adk_core::Result<Box<dyn Session>> {
        let id = req
            .session_id
            .unwrap_or_else(|| uuid::Uuid::new_v4().to_string());
        let key = id.clone();
        self.store
            .call("could not create the session", move |conn| {
                conn.execute(
                    "INSERT OR IGNORE INTO sessions (session_key, deployment, user_id,
                         project_id, conversation_uuid, thread_nonce, created_at, updated_at)
                     VALUES (?1, '', '', '', '', zeroblob(16), ?2, ?2)",
                    params![key, now_ms()],
                )
            })
            .await
            .map_err(|e| adk_error(&e))?;
        let session = self.load(&id).await?.ok_or_else(|| not_found(&id))?;
        Ok(Box::new(session))
    }

    async fn get(&self, req: GetRequest) -> adk_core::Result<Box<dyn Session>> {
        let mut session = self
            .load(&req.session_id)
            .await?
            .ok_or_else(|| not_found(&req.session_id))?;
        if let Some(recent) = req.num_recent_events {
            let start = session.events.len().saturating_sub(recent);
            session.events.drain(..start);
        }
        if let Some(after) = req.after {
            session.events.retain(|event| event.timestamp >= after);
        }
        Ok(Box::new(session))
    }

    async fn list(&self, req: ListRequest) -> adk_core::Result<Vec<Box<dyn Session>>> {
        let limit = i64::try_from(req.limit.unwrap_or(usize::MAX)).unwrap_or(i64::MAX);
        let offset = i64::try_from(req.offset.unwrap_or(0)).unwrap_or(i64::MAX);
        let keys: Vec<String> = self
            .store
            .call("could not list the sessions", move |conn| {
                let mut statement = conn.prepare(
                    "SELECT session_key FROM sessions ORDER BY updated_at DESC LIMIT ?1 OFFSET ?2",
                )?;
                statement
                    .query_map(params![limit, offset], |row| row.get(0))?
                    .collect()
            })
            .await
            .map_err(|e| adk_error(&e))?;
        let mut out: Vec<Box<dyn Session>> = Vec::new();
        for key in keys {
            if let Some(session) = self.load(&key).await? {
                out.push(Box::new(session));
            }
        }
        Ok(out)
    }

    async fn delete(&self, req: DeleteRequest) -> adk_core::Result<()> {
        let key = req.session_id;
        self.store
            .call("could not delete the session", move |conn| {
                conn.execute("DELETE FROM sessions WHERE session_key = ?1", params![key])
                    .map(drop)
            })
            .await
            .map_err(|e| adk_error(&e))
    }

    async fn delete_all_sessions(&self, _app_name: &str, _user_id: &str) -> adk_core::Result<()> {
        self.store
            .call("could not delete the sessions", |conn| {
                conn.execute("DELETE FROM sessions", []).map(drop)
            })
            .await
            .map_err(|e| adk_error(&e))
    }

    /// Append `event` to the session, tagged with the running turn that
    /// holds it (the runner appends the turn's user message and each event
    /// it yields). A session without a running turn is refused: nothing but
    /// a turn writes a desktop session.
    async fn append_event(&self, session_id: &str, mut event: Event) -> adk_core::Result<()> {
        event
            .actions
            .state_delta
            .retain(|key, _| !key.starts_with(adk_session::KEY_PREFIX_TEMP));
        let key = session_id.to_owned();
        let execution = self.store.active.lock().get(&key).cloned();
        let Some(execution_id) = execution else {
            return Err(adk_core::AdkError::session(
                "this session has no running turn to append to",
            ));
        };
        self.store
            .call("could not append to the session", move |conn| {
                let tx = conn.transaction()?;
                let seq: i64 = tx.query_row(
                    "SELECT COALESCE(MAX(seq), 0) + 1 FROM events WHERE session_key = ?1",
                    params![key],
                    |row| row.get(0),
                )?;
                insert_event(
                    &tx,
                    &key,
                    seq,
                    NewEvent {
                        turn_execution_id: execution_id,
                        executed_by: EXECUTED_BY_DESKTOP,
                        response_message_id: None,
                        event,
                    },
                )?;
                refresh_bytes(&tx, &key)?;
                tx.execute(
                    "UPDATE sessions SET updated_at = ?2 WHERE session_key = ?1",
                    params![key, now_ms()],
                )?;
                tx.commit()
            })
            .await
            .map_err(|e| adk_error(&e))
    }

    async fn append_event_for_identity(&self, req: AppendEventRequest) -> adk_core::Result<()> {
        self.append_event(req.identity.session_id.as_ref(), req.event)
            .await
    }
}

/// The desktop's [`StateStore`]: SQLite sessions, and an in-memory
/// checkpointer until pipelines run locally (#1239).
pub struct DesktopStateStore {
    store: Arc<SessionStore>,
    service: Arc<SqliteSessionService>,
    checkpointer: Arc<MemoryCheckpointer>,
}

impl DesktopStateStore {
    /// Open `sessions.sqlite` in `dir`.
    ///
    /// # Errors
    ///
    /// As [`SessionStore::open`].
    pub fn open(dir: &Path) -> Result<Self, HostError> {
        Ok(Self::new(Arc::new(SessionStore::open(dir)?)))
    }

    #[must_use]
    pub fn new(store: Arc<SessionStore>) -> Self {
        Self {
            service: Arc::new(SqliteSessionService {
                store: store.clone(),
            }),
            store,
            checkpointer: Arc::new(MemoryCheckpointer::new()),
        }
    }

    /// The store behind the service: opening, seeding and settling.
    #[must_use]
    pub fn store(&self) -> &Arc<SessionStore> {
        &self.store
    }
}

impl StateStore for DesktopStateStore {
    fn sessions(&self) -> Arc<dyn SessionService> {
        self.service.clone()
    }

    fn checkpointer(&self) -> Arc<dyn Checkpointer> {
        self.checkpointer.clone()
    }
}

#[cfg(all(test, unix))]
mod tests;
