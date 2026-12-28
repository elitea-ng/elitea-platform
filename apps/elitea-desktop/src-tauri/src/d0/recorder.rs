//! What one turn did, as the commit (decision 5c) and the changed-files
//! card need it: the tool steps, the HITL exchanges, the commands run, the
//! paths touched, and a before-image of every file a local file tool was
//! about to change.
//!
//! Before-images cover `write_file`, `edit_file`, `multi_edit` and
//! `apply_patch` (taken before the tool runs), and every file a command
//! created, changed or deleted ([`Recorder::command_changed`], from a scan
//! before and after the command, `super::command_changes`). A command's
//! before-image is the file as the turn's checkpoint holds it, so a file
//! is listed once, against what it was before the turn, whichever wrote
//! it first. A file whose content is not kept (binary, over
//! [`MAX_IMAGE_BYTES`], or known only by its size) is listed with its size
//! before and after and no line diff.

use elitea_object_ids::MemoryId;
use std::collections::BTreeMap;
use std::sync::Mutex;

use elitea_agent_runtime::text::clip_bytes;
use elitea_local_tools::workspace::{Intent, Workspace};
use serde::Serialize;
use serde_json::{Map, Value, json};
use similar::{ChangeTag, TextDiff};

/// Largest file a before-image keeps; larger files are reported changed
/// without a diff, with their sizes.
pub const MAX_IMAGE_BYTES: u64 = 2 * 1024 * 1024;

/// The most before-image bytes the turn keeps for files commands changed,
/// all together; past it a command's file is kept by its size only.
pub const MAX_COMMAND_IMAGE_BYTES: usize = 32 * 1024 * 1024;
/// Largest file whose state at the turn's end is hashed (for the per-file
/// revert of an older turn); a larger one cannot be checked, so is refused.
const MAX_HASHED_BYTES: u64 = 64 * 1024 * 1024;

/// What a file held when the turn ended.
#[derive(Clone, Debug, PartialEq, Eq)]
enum PostState {
    Absent,
    Content([u8; 32]),
}

/// A file as the turn saw it: before its first change, or now.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Image {
    /// It did not exist.
    Absent,
    /// Its content (at most [`MAX_IMAGE_BYTES`]).
    Bytes(Vec<u8>),
    /// It existed, but its content is not kept: over [`MAX_IMAGE_BYTES`],
    /// unreadable, or known only by its stat (a command changed it and no
    /// checkpoint holds it). `digest` when it could be hashed.
    Opaque {
        len: u64,
        mtime_ns: i128,
        digest: Option<[u8; 32]>,
    },
}

impl Image {
    fn len(&self) -> Option<u64> {
        match self {
            Self::Absent => None,
            Self::Bytes(bytes) => Some(bytes.len() as u64),
            Self::Opaque { len, .. } => Some(*len),
        }
    }

    /// Whether the two hold the same content, as far as can be told.
    fn same_as(&self, other: &Self) -> bool {
        match (self, other) {
            (Self::Absent, Self::Absent) => true,
            (Self::Bytes(a), Self::Bytes(b)) => a == b,
            (
                Self::Opaque {
                    len: a_len,
                    mtime_ns: a_time,
                    digest: a_digest,
                },
                Self::Opaque {
                    len: b_len,
                    mtime_ns: b_time,
                    digest: b_digest,
                },
            ) => match (a_digest, b_digest) {
                (Some(a), Some(b)) => a == b && a_len == b_len,
                _ => a_len == b_len && a_time == b_time,
            },
            _ => false,
        }
    }
}
/// The commit's bounds (`LocalTurnWorkReport`).
const MAX_COMMANDS: usize = 500;
const MAX_PATHS: usize = 2000;
const MAX_TOOL_OUTPUT: usize = 64 * 1024;
/// The most tool calls one commit may carry: the server refuses a commit
/// with more (`localturn.MaxToolCalls` in
/// `services/elitea-main/internal/application/localturn/localturn.go`,
/// counted as the keys of `tool_calls` by `CommitLocalTurn` in
/// `internal/infra/db/repos/local_turns.go`). Keep the two equal.
pub const MAX_TOOL_CALLS: usize = 512;
/// The most thinking steps one commit may carry (`localturn.MaxThinkingSteps`
/// in `services/elitea-main/internal/application/localturn/localturn.go`).
pub const MAX_THINKING_STEPS: usize = 512;
/// One model step's reasoning is committed cut at this many bytes (#1228).
pub const MAX_THINKING_BYTES: usize = 32 * 1024;
/// All of a turn's committed reasoning, in bytes: the commit body is at most
/// 8 MiB, and the answer, its tool steps and the report need the rest. Later
/// steps past it are not committed (they were shown, and the local thread
/// history keeps them).
pub const MAX_THINKING_TOTAL_BYTES: usize = 2 * 1024 * 1024;
/// The most HITL exchanges one commit may carry
/// (`localturn.MaxHITLExchanges` in
/// `services/elitea-main/internal/application/localturn/localturn.go`).
pub const MAX_HITL_EXCHANGES: usize = 64;
/// The most Full auto asks one commit carries: the server keeps 50
/// (`localturn.MaxReportedCommands`); `answered` keeps the count.
pub const MAX_FULL_AUTO_ASKS: usize = 50;
/// The bytes of a Full auto ask's command and reason the server keeps
/// (`localturn.MaxReportedCommandBytes`).
const MAX_FULL_AUTO_TEXT: usize = 300;
/// The `source` of an exchange that bypass mode answered.
const SOURCE_BYPASS: &str = super::unattended::SOURCE_BYPASS;
/// The key of a tool step's step record (`computer_step`, contract 1.41).
pub const STEP_RECORD_KEY: &str = "computer_step";
/// The `done` status note of a turn stopped at [`MAX_TOOL_CALLS`].
pub const TOOL_CALL_LIMIT_REACHED: &str = "tool_call_limit_reached";

/// The commit's `tool_calls`: one JSON object whose keys are in the order
/// held here. A `serde_json::Map` cannot keep it (the desktop links
/// serde_json without `preserve_order`, ADR-0029 decision 2: its maps are
/// sorted by key), and the server stores the steps in the object's order.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct ToolCalls(pub Vec<Step>);

/// One tool step: its run id and its trace entry.
pub type Step = (String, Map<String, Value>);

#[cfg(test)]
impl ToolCalls {
    #[must_use]
    pub fn get(&self, run_id: &str) -> Option<&Map<String, Value>> {
        self.0
            .iter()
            .find_map(|(id, entry)| (id == run_id).then_some(entry))
    }

    /// The run ids, in order.
    #[must_use]
    pub fn ids(&self) -> Vec<&str> {
        self.0.iter().map(|(id, _)| id.as_str()).collect()
    }
}

impl Serialize for ToolCalls {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        use serde::ser::SerializeMap as _;
        let mut map = serializer.serialize_map(Some(self.0.len()))?;
        for (id, entry) in &self.0 {
            map.serialize_entry(id, entry)?;
        }
        map.end()
    }
}

/// One changed file, as `turn_changes` answers it.
#[derive(Clone, Debug, Default, Serialize, PartialEq, Eq)]
pub struct FileChange {
    pub path: String,
    pub status: &'static str,
    pub added: u64,
    pub removed: u64,
    pub diff: String,
    /// No line diff: the file is binary, or too large to keep.
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub binary: bool,
    /// Its size before the turn and now (absent: it did not exist).
    #[serde(skip_serializing_if = "Option::is_none")]
    pub size_before: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub size_after: Option<u64>,
    /// The command that changed it first; absent: a file tool did.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub command: Option<String>,
}

#[derive(Default)]
struct State {
    /// Tool steps as they started (concurrent read-only calls start in any
    /// order, and adk runs them before the step's other calls).
    steps: Vec<Step>,
    /// Every call id the model asked for, in the model's order (step after
    /// step): the order the commit lists the steps in.
    planned: Vec<String>,
    hitl: Vec<Value>,
    /// The model steps' reasoning, in call order (the commit's
    /// `thinking_steps`), and the bytes of it kept.
    thinking: Vec<Value>,
    thinking_bytes: usize,
    /// A step did not fit [`MAX_THINKING_TOTAL_BYTES`]: no later one is
    /// committed either (the committed reasoning has no gaps).
    thinking_full: bool,
    commands: Vec<Value>,
    /// Commands that ran on the host in a trusted folder (ADR-0061).
    host_commands: u64,
    /// The folder was trusted when the turn started.
    trusted: bool,
    /// The turn ran in Full auto (issue 3079): what it answered, the first
    /// [`MAX_FULL_AUTO_ASKS`] of them, and how many.
    full_auto: Option<(Vec<Value>, u64)>,
    /// The folder's project instructions (issue 3130): the files found and
    /// whether the thread applied them; `None` when the folder had none.
    project_instructions: Option<(Vec<String>, bool)>,
    paths: Vec<String>,
    enforcement: Option<String>,
    /// What the weakest enforcement left out (Landlock only: credentials
    /// and the app's data not hidden), from the command's result.
    enforcement_note: Option<String>,
    /// Path → the file before the turn first changed it.
    before: BTreeMap<String, Image>,
    /// Path → the command that changed it first (a file tools changed
    /// first is not here).
    commands_by_path: BTreeMap<String, String>,
    /// A command's changes could not be listed: the folder is too large
    /// to scan.
    commands_unlisted: bool,
    /// The bytes of command before-images kept ([`MAX_COMMAND_IMAGE_BYTES`]).
    command_image_bytes: usize,
    /// `(from, to)` of renames a patch made.
    renames: Vec<(String, String)>,
    /// The memories this turn saved and deleted (#1233), in call order.
    memories_saved: Vec<MemoryId>,
    memories_deleted: Vec<MemoryId>,
    /// What each changed file held when the turn ended ([`Recorder::seal`]);
    /// a file that could not be read then is missing.
    after: BTreeMap<String, PostState>,
    /// A `computer_screenshot` call's thumbnail (a JPEG data URL), by run
    /// id, until its `tool_result` takes it (the local transcript only).
    thumbnails: BTreeMap<String, String>,
    /// Screenshot uploads still running (the project's opt-in), by run id,
    /// in call order: [`Recorder::settle_uploads`] writes their outcome
    /// into the step records before the commit is built.
    uploads: Vec<(String, tokio::task::JoinHandle<Option<String>>)>,
}

pub struct Recorder {
    state: Mutex<State>,
    /// The turn's background commands, whose changes are listed at its
    /// end (`super::command_changes`).
    background: super::command_changes::Background,
    /// The key of this turn's typed-text digests (ADR-0047 decision 9): 256
    /// random bits, drawn with the recorder and never stored or sent, so a
    /// digest compares two texts of one turn and cannot be brute-forced
    /// back into a short PIN or password.
    text_key: [u8; 32],
}

impl Default for Recorder {
    fn default() -> Self {
        Self {
            state: Mutex::default(),
            background: super::command_changes::Background::default(),
            text_key: rand::random(),
        }
    }
}

impl std::fmt::Debug for Recorder {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Recorder").finish_non_exhaustive()
    }
}

pub(crate) fn now() -> String {
    chrono::Utc::now().to_rfc3339_opts(chrono::SecondsFormat::Millis, true)
}

/// `text` within `max` bytes: cut at a character boundary, the ellipsis
/// that marks the cut included.
fn truncate(text: &str, max: usize) -> String {
    const MARK: &str = "…";
    if text.len() <= max {
        return text.to_owned();
    }
    format!("{}{MARK}", clip_bytes(text, max.saturating_sub(MARK.len())))
}

impl Recorder {
    fn with<T>(&self, work: impl FnOnce(&mut State) -> T) -> Option<T> {
        self.state.lock().ok().map(|mut state| work(&mut state))
    }

    /// The model asked for these calls, in this order (one model step).
    pub fn calls_planned<'a>(&self, call_ids: impl IntoIterator<Item = &'a str>) {
        self.with(|state| {
            for id in call_ids {
                if !state.planned.iter().any(|known| known == id) {
                    state.planned.push(id.to_owned());
                }
            }
        });
    }

    /// A turn's own tool call, for the recorder's tests.
    #[cfg(test)]
    #[must_use]
    pub fn tool_started(&self, run_id: &str, tool_name: &str, inputs: &Value) -> bool {
        self.tool_started_under(run_id, tool_name, inputs, None)
    }

    /// A tool call is about to begin: recorded, unless the turn already
    /// holds [`MAX_TOOL_CALLS`] (then `false`: the call must not run, as
    /// the commit could not carry it). A call made under another agent (a
    /// sub-agent's, #1226) has `hierarchy`: its `parent_agent_call_id`,
    /// `parent_agent_path`, `sibling_ordinal` and `parent_agent_name`, the
    /// shape the cloud worker writes for a nested agent's calls. It counts
    /// toward the cap like any call.
    #[must_use]
    pub fn tool_started_under(
        &self,
        run_id: &str,
        tool_name: &str,
        inputs: &Value,
        hierarchy: Option<&Map<String, Value>>,
    ) -> bool {
        let mut entry = Map::new();
        entry.insert("run_id".into(), json!(run_id));
        entry.insert("tool_name".into(), json!(tool_name));
        entry.insert(
            "tool_inputs".into(),
            if inputs.is_object() {
                inputs.clone()
            } else {
                json!({})
            },
        );
        entry.insert("timestamp_start".into(), json!(now()));
        if let Some(hierarchy) = hierarchy {
            entry.extend(hierarchy.iter().map(|(k, v)| (k.clone(), v.clone())));
        }
        self.with(|state| {
            if state.steps.len() >= MAX_TOOL_CALLS {
                return false;
            }
            state.steps.push((run_id.to_owned(), entry));
            true
        })
        // A poisoned recorder records nothing, so its commit is within the cap.
        .unwrap_or(true)
    }

    /// The turn holds [`MAX_TOOL_CALLS`]: it stops, and is not continued.
    #[must_use]
    pub fn tool_call_limit_reached(&self) -> bool {
        self.with(|state| state.steps.len() >= MAX_TOOL_CALLS)
            .unwrap_or(false)
    }

    /// A tool call ended; `error` is its error text, if it failed.
    pub fn tool_finished(&self, run_id: &str, output: &Value, error: Option<&str>) {
        let text = match output {
            Value::String(text) => text.clone(),
            other => other.to_string(),
        };
        self.with(|state| {
            if let Some((_, entry)) = state.steps.iter_mut().rev().find(|(id, _)| id == run_id) {
                entry.insert(
                    "tool_output".into(),
                    json!(truncate(&text, MAX_TOOL_OUTPUT)),
                );
                entry.insert("timestamp_finish".into(), json!(now()));
                entry.insert(
                    "finish_reason".into(),
                    json!(if error.is_some() { "error" } else { "stop" }),
                );
                if let Some(error) = error {
                    entry.insert("error".into(), json!(truncate(error, 4096)));
                }
            }
        });
    }

    /// The step record of a `computer` call (ADR-0047 decision 9), on its
    /// tool step as `computer_step`: the platform keeps it as the call's
    /// run step. It never holds typed text (`computer_tools::step_record`).
    pub fn step_record(&self, run_id: &str, record: Value) {
        self.step_record_under(STEP_RECORD_KEY, run_id, record);
    }

    /// A step record under `key` on `run_id`'s tool step: `computer_step`
    /// (ADR-0047 decision 9), `browser_step` (ADR-0048 decision 9,
    /// contract 1.42) or `local_step` (ADR-0058 E9.8a). None ever holds
    /// typed text.
    pub fn step_record_under(&self, key: &str, run_id: &str, record: Value) {
        self.with(|state| {
            if let Some((_, entry)) = state.steps.iter_mut().rev().find(|(id, _)| id == run_id) {
                entry.insert(key.into(), record);
            }
        });
    }

    /// A refused local tool call's step record (ADR-0058 E9.8a, contract
    /// 1.79), on its tool step as `local_step`: `{v, tool, outcome_kind}`
    /// only, never the call's arguments. A local call that ran has none.
    pub fn local_step(&self, run_id: &str, tool: &str, kind: super::outcome_kind::OutcomeKind) {
        self.step_record_under(
            super::outcome_kind::LOCAL_STEP_KEY,
            run_id,
            json!({ "v": 1, "tool": tool, "outcome_kind": kind.as_str() }),
        );
    }

    /// A screenshot's thumbnail for the local transcript (ADR-0047
    /// decision 9): its `tool_result` carries it, the commit never does.
    pub fn screenshot_thumbnail(&self, run_id: &str, data_url: String) {
        self.with(|state| state.thumbnails.insert(run_id.to_owned(), data_url));
    }

    /// The typed-text digest of this turn: `hmac-sha256:<hex>` under the
    /// turn's own key (never stored or sent).
    #[must_use]
    pub fn text_digest(&self, text: &str) -> String {
        use hmac::{KeyInit as _, Mac as _};
        let mut mac = <hmac::Hmac<sha2::Sha256>>::new_from_slice(&self.text_key)
            .expect("an HMAC takes a key of any length");
        mac.update(text.as_bytes());
        let tag = mac.finalize().into_bytes();
        let mut hex = String::with_capacity(tag.len() * 2);
        for byte in tag {
            use std::fmt::Write as _;
            let _ = write!(hex, "{byte:02x}");
        }
        format!("hmac-sha256:{hex}")
    }

    /// A screenshot upload of `run_id` started; its outcome (the stored
    /// path, or `None`) lands in the step record at
    /// [`Recorder::settle_uploads`].
    pub fn upload_started(&self, run_id: &str, upload: tokio::task::JoinHandle<Option<String>>) {
        let mut upload = Some(upload);
        self.with(|state| {
            if let Some(upload) = upload.take() {
                state.uploads.push((run_id.to_owned(), upload));
            }
        });
        // A poisoned recorder records nothing: the upload stops.
        if let Some(upload) = upload {
            upload.abort();
        }
    }

    /// Wait for the turn's screenshot uploads, at most `wait` in all, and
    /// record each: `uploaded` and `artifact`, or `uploaded: false` for one
    /// that failed or did not finish in time (it is stopped). Called once
    /// the turn's run ended, before the commit body is built.
    pub async fn settle_uploads(&self, wait: std::time::Duration) {
        let Some(uploads) = self.with(|state| std::mem::take(&mut state.uploads)) else {
            return;
        };
        let deadline = tokio::time::Instant::now() + wait;
        for (run_id, mut upload) in uploads {
            let stored = match tokio::time::timeout_at(deadline, &mut upload).await {
                Ok(Ok(stored)) => stored,
                Ok(Err(_)) => None,
                Err(_) => {
                    upload.abort();
                    None
                }
            };
            self.with(|state| {
                if let Some((_, entry)) = state.steps.iter_mut().rev().find(|(id, _)| *id == run_id)
                    && let Some(Value::Object(shot)) = entry
                        .get_mut(STEP_RECORD_KEY)
                        .and_then(|record| record.get_mut("screenshot"))
                {
                    shot.insert("uploaded".into(), json!(stored.is_some()));
                    if let Some(artifact) = stored {
                        shot.insert("artifact".into(), json!(artifact));
                    }
                }
            });
        }
    }

    /// The thumbnail of `run_id`'s screenshot, taken once.
    #[must_use]
    pub fn take_thumbnail(&self, run_id: &str) -> Option<String> {
        self.with(|state| state.thumbnails.remove(run_id)).flatten()
    }

    /// One model step's reasoning (#1228), as the runtime's
    /// `thinking_steps` entry the cloud worker writes (`type`
    /// `ChatGeneration`, `thinking`, the step's times, and its model in
    /// `message.response_metadata.model_name`), bounded by
    /// [`MAX_THINKING_BYTES`], [`MAX_THINKING_STEPS`] and
    /// [`MAX_THINKING_TOTAL_BYTES`]: past either of the last two no later
    /// step is committed.
    pub fn thinking_step(&self, thinking: &str, model_name: &str, started: &str, finished: &str) {
        if thinking.is_empty() {
            return;
        }
        let thinking = truncate(thinking, MAX_THINKING_BYTES);
        self.with(|state| {
            if state.thinking_full
                || state.thinking.len() >= MAX_THINKING_STEPS
                || state.thinking_bytes + thinking.len() > MAX_THINKING_TOTAL_BYTES
            {
                state.thinking_full = true;
                return;
            }
            state.thinking_bytes += thinking.len();
            state.thinking.push(json!({
                "tool_run_id": uuid::Uuid::new_v4().to_string(),
                "type": "ChatGeneration",
                "thinking": thinking,
                "timestamp_start": started,
                "timestamp_finish": finished,
                "message": {"response_metadata": {"model_name": model_name}},
            }));
        });
    }

    /// The commit's `thinking_steps`.
    #[must_use]
    pub fn thinking_steps(&self) -> Vec<Value> {
        self.with(|state| state.thinking.clone())
            .unwrap_or_default()
    }

    pub fn hitl_exchange(&self, exchange: Value) {
        self.with(|state| state.hitl.push(exchange));
    }

    /// The commit's `hitl_exchanges`: at most [`MAX_HITL_EXCHANGES`], in
    /// the order they happened. When there are more, the exchanges that
    /// bypass mode answered give way first: the platform records the
    /// others in the approval ledger.
    #[must_use]
    pub fn hitl_exchanges(&self) -> Vec<Value> {
        let all = self.with(|state| state.hitl.clone()).unwrap_or_default();
        let bypassed = |exchange: &Value| exchange["source"] == SOURCE_BYPASS;
        let others = all.iter().filter(|e| !bypassed(e)).count();
        let mut room = MAX_HITL_EXCHANGES.saturating_sub(others);
        let mut kept_others = 0;
        all.into_iter()
            .filter(|exchange| {
                if bypassed(exchange) {
                    let keep = room > 0;
                    room = room.saturating_sub(1);
                    keep
                } else {
                    kept_others += 1;
                    kept_others <= MAX_HITL_EXCHANGES
                }
            })
            .collect()
    }

    /// A command the shell tool ran, from its result.
    pub fn command(&self, command: &str, result: &Value) {
        self.with(|state| {
            if result.get("execution").and_then(Value::as_str) == Some("host") {
                state.host_commands += 1;
            }
            if state.commands.len() < MAX_COMMANDS {
                let mut entry = json!({ "command": command });
                if let Some(code) = result.get("exit_code").and_then(Value::as_i64) {
                    entry["exit_code"] = json!(code);
                }
                if result.get("execution").and_then(Value::as_str) == Some("host") {
                    entry["execution"] = json!("host");
                }
                // A background process (#1223): its id, and its state as the
                // turn left it (`process_ended` brings it up to date).
                if let Some(id) = result.get("process_id").and_then(Value::as_str) {
                    entry["background"] = json!(true);
                    entry["process_id"] = json!(id);
                    entry["tty"] = json!(result.get("tty").and_then(Value::as_bool) == Some(true));
                    if let Some(status) = result.get("status").and_then(Value::as_str) {
                        entry["status"] = json!(status);
                    }
                }
                state.commands.push(entry);
            }
            if let Some(level) = result.get("enforcement").and_then(Value::as_str) {
                let rank = |l: &str| match l {
                    "full" => 2,
                    "partial" => 1,
                    _ => 0,
                };
                let weaker = state
                    .enforcement
                    .as_deref()
                    .is_none_or(|current| rank(level) < rank(current));
                if weaker {
                    state.enforcement = Some(level.to_owned());
                    state.enforcement_note = None;
                }
                if state.enforcement.as_deref() == Some(level)
                    && let Some(note) = result.get("enforcement_note").and_then(Value::as_str)
                {
                    state.enforcement_note = Some(note.to_owned());
                }
            }
        });
    }

    /// A call to one of the person's local MCP servers (#1230), from its
    /// result: listed with the commands (the server's audit keeps
    /// `command`), as `mcp <server> <tool>`, never with its arguments.
    pub fn mcp_call(&self, result: &Value) {
        let text = |key: &str| result.get(key).and_then(Value::as_str).unwrap_or_default();
        let (server, tool) = (text("server"), text("tool"));
        if server.is_empty() || tool.is_empty() {
            return;
        }
        self.with(|state| {
            if state.commands.len() < MAX_COMMANDS {
                state.commands.push(json!({
                    "command": format!("mcp {server} {tool}"),
                    "mcp": {
                        "server": server,
                        "tool": tool,
                        "read_only": result.get("read_only") == Some(&Value::Bool(true)),
                    },
                    "status": text("status"),
                }));
            }
        });
    }

    /// A background process's state at the turn's end: its command entry
    /// gets the final `status` and `exit_code` (a pinned or kept one is
    /// still `running`).
    pub fn process_ended(&self, info: &elitea_local_tools::process::ProcessInfo) {
        self.with(|state| {
            let entry = state
                .commands
                .iter_mut()
                .find(|entry| entry["process_id"].as_str() == Some(info.process_id.as_str()));
            if let Some(entry) = entry {
                entry["status"] = json!(info.status);
                if let Some(code) = info.exit_code {
                    entry["exit_code"] = json!(code);
                }
            }
        });
    }

    /// Whether the turn already recorded `path` (workspace-relative,
    /// resolved) as changed.
    #[must_use]
    pub fn knows(&self, path: &str) -> bool {
        self.with(|state| state.before.contains_key(path))
            .unwrap_or(true)
    }

    /// A command created, changed or deleted `path` (workspace-relative,
    /// resolved) and the turn had not recorded it: `before` is what it
    /// held before the turn. A file the turn already recorded keeps its
    /// first before-image and its first writer.
    pub fn command_changed(&self, path: &str, before: Image, command: &str) {
        self.with(|state| {
            if state.before.contains_key(path) {
                return;
            }
            // Within the turn's budget the bytes are kept; past it, the size.
            let before = match before {
                Image::Bytes(bytes)
                    if state.command_image_bytes + bytes.len() > MAX_COMMAND_IMAGE_BYTES =>
                {
                    Image::Opaque {
                        len: bytes.len() as u64,
                        mtime_ns: 0,
                        digest: None,
                    }
                }
                Image::Bytes(bytes) => {
                    state.command_image_bytes += bytes.len();
                    Image::Bytes(bytes)
                }
                other => other,
            };
            state.before.insert(path.to_owned(), before);
            state
                .commands_by_path
                .insert(path.to_owned(), truncate(command, 300));
            if state.paths.len() < MAX_PATHS && !state.paths.iter().any(|known| known == path) {
                state.paths.push(path.to_owned());
            }
        });
    }

    /// The turn's background commands.
    #[must_use]
    pub fn background(&self) -> &super::command_changes::Background {
        &self.background
    }

    /// A command ran that may have changed files the turn cannot list (the
    /// folder is too large to scan).
    pub fn commands_unlisted(&self) {
        self.with(|state| state.commands_unlisted = true);
    }

    /// The turn kept as many command before-images as it may
    /// ([`MAX_COMMAND_IMAGE_BYTES`]): no more are read.
    #[must_use]
    pub fn command_images_full(&self) -> bool {
        self.with(|state| state.command_image_bytes >= MAX_COMMAND_IMAGE_BYTES)
            .unwrap_or(true)
    }

    /// Whether some command's changes could not be listed.
    #[must_use]
    pub fn has_unlisted_commands(&self) -> bool {
        self.with(|state| state.commands_unlisted).unwrap_or(false)
    }

    /// Before the first change of `paths` (workspace-relative, as the model
    /// named them) in this turn, keep what they hold now.
    pub fn before_change(&self, workspace: &Workspace, paths: &[String]) {
        for path in paths {
            let Ok(resolved) = workspace.resolve(path, Intent::Read) else {
                continue;
            };
            let key = resolved.display_string();
            let known = self
                .with(|state| state.before.contains_key(&key))
                .unwrap_or(true);
            if known {
                continue;
            }
            let image = read_image(workspace, &resolved);
            self.with(|state| {
                state.before.entry(key.clone()).or_insert(image);
                if state.paths.len() < MAX_PATHS && !state.paths.contains(&key) {
                    state.paths.push(key);
                }
            });
        }
    }

    pub fn renamed(&self, from: &str, to: &str) {
        self.with(|state| state.renames.push((from.to_owned(), to.to_owned())));
    }

    /// The commit's `tool_calls` map, keyed by run id, in the model's call
    /// order (a call the model's answer did not name keeps its start
    /// order, after the named ones). A sub-agent's calls follow the
    /// `spawn_agent` call that started it, in their start order.
    #[must_use]
    pub fn tool_calls(&self) -> ToolCalls {
        self.with(|state| {
            let position = |id: &str| state.planned.iter().position(|known| known == id);
            let order = |(id, entry): &Step| {
                position(id)
                    .or_else(|| {
                        entry
                            .get("parent_agent_call_id")
                            .and_then(Value::as_str)
                            .and_then(position)
                    })
                    .unwrap_or(usize::MAX)
            };
            let mut steps: Vec<(usize, &Step)> = state.steps.iter().enumerate().collect();
            steps.sort_by_key(|(started, step)| (order(step), *started));
            ToolCalls(steps.into_iter().map(|(_, step)| step.clone()).collect())
        })
        .unwrap_or_default()
    }

    /// A memory this turn saved (`save_memory`).
    pub fn memory_saved(&self, id: MemoryId) {
        self.with(|state| state.memories_saved.push(id));
    }

    /// A memory this turn deleted (`delete_memory`).
    pub fn memory_deleted(&self, id: MemoryId) {
        self.with(|state| state.memories_deleted.push(id));
    }

    /// The folder is trusted for this turn (ADR-0061): the report says so.
    pub fn set_trusted(&self, trusted: bool) {
        let _ = self.with(|state| state.trusted = trusted);
    }

    /// The folder's project instructions this turn found (issue 3130) and
    /// whether the thread applied them: the report carries
    /// `project_instructions` when there were some.
    pub fn set_project_instructions(&self, files: &[String], applied: bool) {
        let _ = self.with(|state| {
            state.project_instructions = (!files.is_empty()).then(|| (files.to_vec(), applied));
        });
    }

    /// The turn runs in Full auto (issue 3079): the report carries
    /// `full_auto`, even when it answered nothing.
    pub fn set_full_auto(&self, on: bool) {
        let _ = self.with(|state| state.full_auto = on.then(|| (Vec::new(), 0)));
    }

    /// A question Full auto answered (`held`: one on its hard-deny list it
    /// left to the person, or declined unattended). `tainted`: the taint
    /// gate asked it. Only in a Full auto turn.
    pub fn full_auto_ask(&self, command: &str, reason: &str, tainted: bool, held: bool) {
        let _ = self.with(|state| {
            if let Some((asks, answered)) = state.full_auto.as_mut() {
                if !held {
                    *answered += 1;
                }
                if asks.len() < MAX_FULL_AUTO_ASKS {
                    asks.push(json!({
                        "command": clip_bytes(command, MAX_FULL_AUTO_TEXT),
                        "reason": clip_bytes(reason, MAX_FULL_AUTO_TEXT),
                        "tainted": tainted,
                        "held": held,
                    }));
                }
            }
        });
    }

    /// How many commands ran on the host this turn.
    #[must_use]
    pub fn host_commands(&self) -> u64 {
        self.with(|state| state.host_commands).unwrap_or(0)
    }

    /// The commit's `local_work` report: `memories_saved` and
    /// `memories_deleted` only when the turn saved or deleted one; with
    /// `host_commands` and `trusted` for a trusted folder (ADR-0061).
    #[must_use]
    pub fn work_report(&self, sandbox_mode: &str) -> Value {
        self.with(|state| {
            let mut report = json!({
                "sandbox_mode": sandbox_mode,
                "commands": state.commands,
                "paths_touched": state.paths,
            });
            if let Some(enforcement) = &state.enforcement {
                report["enforcement"] = json!(enforcement);
            }
            if let Some(note) = &state.enforcement_note {
                report["enforcement_note"] = json!(note);
            }
            // ADR-0061: what ran outside the sandbox (the server stamps
            // `local_work.ran_outside_sandbox` from it).
            if state.host_commands > 0 {
                report["host_commands"] = json!(state.host_commands);
            }
            if state.trusted || state.host_commands > 0 {
                report["trusted"] = json!(true);
            }
            // Issue 3079: what Full auto answered (contract 1.69).
            if let Some((asks, answered)) = &state.full_auto {
                report["full_auto"] = json!({ "answered": answered, "asks": asks });
            }
            // Issue 3130: whether the folder's project instructions applied
            // (contract 1.70).
            if let Some((files, applied)) = &state.project_instructions {
                report["project_instructions"] = json!({ "applied": applied, "files": files });
            }
            if !state.memories_saved.is_empty() {
                report["memories_saved"] = json!(state.memories_saved);
            }
            if !state.memories_deleted.is_empty() {
                report["memories_deleted"] = json!(state.memories_deleted);
            }
            report
        })
        .unwrap_or_else(|| json!({}))
    }

    /// At the turn's end: what each file its file tools changed holds now,
    /// kept as a hash (the per-file revert of an older turn checks it).
    pub fn seal(&self, workspace: &Workspace) {
        let Some(paths) = self.with(|state| state.before.keys().cloned().collect::<Vec<_>>())
        else {
            return;
        };
        let after: BTreeMap<String, PostState> = paths
            .into_iter()
            .filter_map(|path| post_state(workspace, &path).map(|state| (path, state)))
            .collect();
        self.with(|state| state.after = after);
    }

    /// Whether `path` (workspace-relative, as `turn_changes` lists it)
    /// still holds what this turn left in it. `false` when the turn did
    /// not record the file, or it cannot be read now or could not then.
    #[must_use]
    pub fn unchanged_since_turn(&self, workspace: &Workspace, path: &str) -> bool {
        let Ok(resolved) = workspace.resolve(path, Intent::Read) else {
            return false;
        };
        let key = resolved.display_string();
        let Some(Some(then)) = self.with(|state| state.after.get(&key).cloned()) else {
            return false;
        };
        post_state(workspace, &key).is_some_and(|now| now == then)
    }

    /// The files the turn changed (its file tools and its commands),
    /// against their before-images.
    #[must_use]
    pub fn changes(&self, workspace: &Workspace) -> Vec<FileChange> {
        let Some((before, renames, commands)) = self.with(|state| {
            (
                state.before.clone(),
                state.renames.clone(),
                state.commands_by_path.clone(),
            )
        }) else {
            return Vec::new();
        };
        let mut changes = Vec::new();
        let mut consumed = Vec::new();
        for (from, to) in &renames {
            let (Some(old @ (Image::Bytes(_) | Image::Opaque { .. })), Some(Image::Absent)) =
                (before.get(from), before.get(to))
            else {
                continue;
            };
            let now_from = current(workspace, from);
            let now_to = current(workspace, to);
            if now_from == Image::Absent && now_to != Image::Absent {
                let mut change = diff(to, old, &now_to);
                change.status = "renamed";
                changes.push(change);
                consumed.push(from.clone());
                consumed.push(to.clone());
            }
        }
        for (path, old) in &before {
            if consumed.contains(path) {
                continue;
            }
            let new = current(workspace, path);
            if old.same_as(&new) {
                continue;
            }
            let mut change = diff(path, old, &new);
            change.command = commands.get(path).cloned();
            changes.push(change);
        }
        changes
    }
}

/// What `path` holds now, as a before-image keeps it.
pub fn read_image(workspace: &Workspace, path: &elitea_local_tools::workspace::WsPath) -> Image {
    use elitea_local_tools::workspace::EntryKind;
    let stamp = match workspace.stamp(path) {
        Ok(Some(stamp)) if stamp.kind == EntryKind::File => stamp,
        _ => return Image::Absent,
    };
    if let Ok(file) = workspace.read(path, MAX_IMAGE_BYTES) {
        return Image::Bytes(file.bytes);
    }
    Image::Opaque {
        len: stamp.len,
        mtime_ns: stamp.mtime_ns,
        digest: workspace
            .read(path, MAX_HASHED_BYTES)
            .ok()
            .map(|file| file.stamp.sha256),
    }
}

/// What `path` holds now; `None` when it cannot be told (unreadable, too
/// large to hash, outside the workspace's view).
fn post_state(workspace: &Workspace, path: &str) -> Option<PostState> {
    let resolved = workspace.resolve(path, Intent::Read).ok()?;
    match workspace.stat(&resolved) {
        Ok(None) => Some(PostState::Absent),
        Ok(Some(_)) => workspace
            .read(&resolved, MAX_HASHED_BYTES)
            .ok()
            .map(|file| PostState::Content(file.stamp.sha256)),
        Err(_) => None,
    }
}

fn current(workspace: &Workspace, path: &str) -> Image {
    match workspace.resolve(path, Intent::Read) {
        Ok(resolved) => read_image(workspace, &resolved),
        Err(_) => Image::Absent,
    }
}

/// The bytes of an image whose content is kept (`Some(empty)` for an
/// absent file), `None` for one whose content is not.
fn kept(image: &Image) -> Option<&[u8]> {
    match image {
        Image::Absent => Some(&[]),
        Image::Bytes(bytes) => Some(bytes),
        Image::Opaque { .. } => None,
    }
}

/// [`diff`] of two contents (`None`: absent).
pub(crate) fn diff_bytes(path: &str, old: Option<&[u8]>, new: Option<&[u8]>) -> FileChange {
    let image =
        |bytes: Option<&[u8]>| bytes.map_or(Image::Absent, |bytes| Image::Bytes(bytes.to_vec()));
    diff(path, &image(old), &image(new))
}

pub(crate) fn diff(path: &str, old: &Image, new: &Image) -> FileChange {
    let status = match (old, new) {
        (Image::Absent, _) => "added",
        (_, Image::Absent) => "deleted",
        _ => "modified",
    };
    let sized = FileChange {
        path: path.to_owned(),
        status,
        size_before: old.len(),
        size_after: new.len(),
        ..FileChange::default()
    };
    let texts = kept(old).zip(kept(new)).and_then(|(old, new)| {
        Some((
            std::str::from_utf8(old).ok()?,
            std::str::from_utf8(new).ok()?,
        ))
    });
    let Some((old_text, new_text)) = texts else {
        // Binary, or not kept: changed, with its sizes, no line diff.
        return FileChange {
            binary: true,
            ..sized
        };
    };
    let (old, new) = (
        (*old != Image::Absent).then_some(()),
        (*new != Image::Absent).then_some(()),
    );
    let text_diff = TextDiff::from_lines(old_text, new_text);
    let (mut added, mut removed) = (0, 0);
    for change in text_diff.iter_all_changes() {
        match change.tag() {
            ChangeTag::Insert => added += 1,
            ChangeTag::Delete => removed += 1,
            ChangeTag::Equal => {}
        }
    }
    let unified = text_diff
        .unified_diff()
        .context_radius(3)
        .header(
            &if old.is_some() {
                format!("a/{path}")
            } else {
                "/dev/null".to_owned()
            },
            &if new.is_some() {
                format!("b/{path}")
            } else {
                "/dev/null".to_owned()
            },
        )
        .to_string();
    FileChange {
        added,
        removed,
        diff: unified,
        ..sized
    }
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;

    #[test]
    fn a_cut_text_stays_within_its_bound_ellipsis_included() {
        assert_eq!(truncate("short", 10), "short");
        let cut = truncate(&"x".repeat(MAX_THINKING_BYTES + 10), MAX_THINKING_BYTES);
        assert_eq!(cut.len(), MAX_THINKING_BYTES);
        assert!(cut.ends_with('…'));
        // Never inside a character: "é" is two bytes.
        let cut = truncate(&"é".repeat(10), 8);
        assert!(cut.len() <= 8, "{cut}");
        assert_eq!(cut, "éé…");
    }

    /// The commit keeps every source's exchanges in order, at most 64: the
    /// bypassed ones give way first.
    #[test]
    fn bypassed_exchanges_give_way_at_the_commits_bound() {
        let recorder = Recorder::default();
        let exchange =
            |n: usize, source: &str| json!({ "interrupt_id": format!("i{n}"), "source": source });
        recorder.hitl_exchange(exchange(0, "person"));
        for n in 1..=70 {
            recorder.hitl_exchange(exchange(n, "bypass"));
        }
        recorder.hitl_exchange(exchange(71, "grant"));
        recorder.hitl_exchange(exchange(72, "timeout"));
        let kept = recorder.hitl_exchanges();
        assert_eq!(kept.len(), MAX_HITL_EXCHANGES);
        assert_eq!(kept[0]["interrupt_id"], "i0");
        assert_eq!(kept[61]["interrupt_id"], "i61", "61 bypassed ones fit");
        assert_eq!(kept[62]["interrupt_id"], "i71");
        assert_eq!(kept[63]["interrupt_id"], "i72");
        let few = Recorder::default();
        few.hitl_exchange(exchange(0, "bypass"));
        few.hitl_exchange(exchange(1, "person"));
        assert_eq!(few.hitl_exchanges().len(), 2);
    }

    #[test]
    fn thinking_past_the_total_stops_without_gaps() {
        let recorder = Recorder::default();
        let step = "t".repeat(MAX_THINKING_BYTES * 2);
        // A short step, then whole ones until less than a whole one is left.
        recorder.thinking_step("first", "m", "a", "b");
        let fit = MAX_THINKING_TOTAL_BYTES / MAX_THINKING_BYTES;
        for _ in 1..fit {
            recorder.thinking_step(&step, "m", "a", "b");
        }
        assert_eq!(recorder.thinking_steps().len(), fit);
        // Each step is cut within its bound.
        assert!(
            recorder
                .thinking_steps()
                .iter()
                .all(|s| s["thinking"].as_str().unwrap().len() <= MAX_THINKING_BYTES)
        );
        // The step that does not fit, and every later one however small,
        // stay out.
        recorder.thinking_step(&step, "m", "a", "b");
        recorder.thinking_step("small", "m", "a", "b");
        assert_eq!(recorder.thinking_steps().len(), fit);
    }

    #[test]
    fn changes_are_diffed_against_before_images() {
        let dir = tempfile::tempdir().unwrap();
        std::fs::write(dir.path().join("a.txt"), "one\ntwo\n").unwrap();
        std::fs::write(dir.path().join("gone.txt"), "x\n").unwrap();
        let workspace = Workspace::open(dir.path(), &[]).unwrap();
        let recorder = Recorder::default();
        recorder.before_change(
            &workspace,
            &[
                "a.txt".into(),
                "new.txt".into(),
                "gone.txt".into(),
                "same.txt".into(),
            ],
        );
        std::fs::write(dir.path().join("a.txt"), "one\nTWO\nthree\n").unwrap();
        std::fs::write(dir.path().join("new.txt"), "hi\n").unwrap();
        std::fs::remove_file(dir.path().join("gone.txt")).unwrap();
        // A second capture of a changed path keeps the first image.
        recorder.before_change(&workspace, &["a.txt".into()]);
        let changes = recorder.changes(&workspace);
        let by_path: BTreeMap<_, _> = changes.iter().map(|c| (c.path.as_str(), c)).collect();
        assert_eq!(by_path.len(), 3);
        assert_eq!(by_path["a.txt"].status, "modified");
        assert_eq!((by_path["a.txt"].added, by_path["a.txt"].removed), (2, 1));
        assert!(by_path["a.txt"].diff.contains("-two\n"));
        assert!(by_path["a.txt"].diff.contains("+TWO\n"));
        assert_eq!(by_path["new.txt"].status, "added");
        assert!(by_path["new.txt"].diff.starts_with("--- /dev/null"));
        assert_eq!(by_path["gone.txt"].status, "deleted");
        let report = recorder.work_report("workspace-write");
        assert_eq!(report["paths_touched"].as_array().unwrap().len(), 4);
    }

    #[test]
    fn a_file_is_unchanged_since_the_turn_only_while_it_holds_the_turns_result() {
        let dir = tempfile::tempdir().unwrap();
        std::fs::write(dir.path().join("a.txt"), "before\n").unwrap();
        let workspace = Workspace::open(dir.path(), &[]).unwrap();
        let recorder = Recorder::default();
        recorder.before_change(&workspace, &["a.txt".into(), "made.txt".into()]);
        std::fs::write(dir.path().join("a.txt"), "the turn's\n").unwrap();
        std::fs::write(dir.path().join("made.txt"), "new\n").unwrap();
        recorder.seal(&workspace);
        assert!(recorder.unchanged_since_turn(&workspace, "a.txt"));
        assert!(recorder.unchanged_since_turn(&workspace, "./made.txt"));
        // Edited since (by the person or a later turn): no longer.
        std::fs::write(dir.path().join("a.txt"), "edited later\n").unwrap();
        assert!(!recorder.unchanged_since_turn(&workspace, "a.txt"));
        std::fs::remove_file(dir.path().join("made.txt")).unwrap();
        assert!(!recorder.unchanged_since_turn(&workspace, "made.txt"));
        // A file the turn did not change cannot be vouched for.
        std::fs::write(dir.path().join("other.txt"), "x").unwrap();
        assert!(!recorder.unchanged_since_turn(&workspace, "other.txt"));
    }

    #[test]
    fn mcp_calls_are_reported_without_their_arguments() {
        let recorder = Recorder::default();
        recorder.mcp_call(&json!({
            "server": "fx", "tool": "echo", "read_only": true, "status": "ok",
            "text": "the secret answer",
        }));
        recorder.mcp_call(&json!({ "status": "ok" }));
        let report = recorder.work_report("workspace-write");
        assert_eq!(report["commands"].as_array().map(Vec::len), Some(1));
        assert_eq!(report["commands"][0]["command"], "mcp fx echo");
        assert_eq!(
            report["commands"][0]["mcp"],
            json!({"server": "fx", "tool": "echo", "read_only": true})
        );
        assert!(!report.to_string().contains("secret"));
    }

    #[test]
    fn the_work_report_keeps_commands_and_the_weakest_enforcement() {
        let recorder = Recorder::default();
        recorder.command(
            "cargo test",
            &json!({"exit_code": 0, "enforcement": "full"}),
        );
        assert!(
            recorder.work_report("read-only")["enforcement_note"].is_null(),
            "no note under full enforcement"
        );
        recorder.command(
            "make",
            &json!({"exit_code": 2, "enforcement": "partial",
                "enforcement_note": elitea_local_tools::sandbox::LANDLOCK_GAPS}),
        );
        recorder.command("ls", &json!({"exit_code": 0, "enforcement": "full"}));
        let report = recorder.work_report("read-only");
        assert_eq!(report["enforcement"], "partial");
        assert_eq!(
            report["enforcement_note"],
            elitea_local_tools::sandbox::LANDLOCK_GAPS,
            "the report says credentials and the app's data were not hidden"
        );
        assert_eq!(
            report["commands"][1],
            json!({"command": "make", "exit_code": 2})
        );
        assert_eq!(report["sandbox_mode"], "read-only");
    }

    #[test]
    fn tool_steps_carry_the_trace_keys_the_commit_stores() {
        let recorder = Recorder::default();
        assert!(recorder.tool_started("call-1", "read_file", &json!({"path": "a"})));
        recorder.tool_finished("call-1", &json!({"status": "error"}), Some("not found"));
        let calls = recorder.tool_calls();
        let entry = calls.get("call-1").unwrap();
        assert_eq!(entry["tool_name"], "read_file");
        assert_eq!(entry["error"], "not found");
        assert_eq!(entry["finish_reason"], "error");
        assert!(entry["timestamp_start"].as_str().unwrap().ends_with('Z'));
        assert!(entry["tool_output"].is_string());
    }

    #[test]
    fn tool_steps_are_listed_in_the_models_order_whatever_order_they_ran_in() {
        let recorder = Recorder::default();
        // The model asked for z, m, a (ids sort the other way); they started
        // a, z, m and finished in yet another order.
        recorder.calls_planned(["call-z", "call-m", "call-a"]);
        for id in ["call-a", "call-z", "call-m"] {
            assert!(recorder.tool_started(id, "read_file", &json!({})));
        }
        for id in ["call-m", "call-a", "call-z"] {
            recorder.tool_finished(id, &json!("ok"), None);
        }
        // A call the answer did not name (none today) goes last.
        assert!(recorder.tool_started("call-0", "read_file", &json!({})));
        let calls = recorder.tool_calls();
        assert_eq!(calls.ids(), ["call-z", "call-m", "call-a", "call-0"]);
        let text = serde_json::to_string(&calls).unwrap();
        let at = |id: &str| text.find(&format!("\"{id}\"")).unwrap();
        assert!(
            at("call-z") < at("call-m")
                && at("call-m") < at("call-a")
                && at("call-a") < at("call-0"),
            "{text}"
        );
    }

    #[test]
    fn a_turn_records_at_most_the_tool_calls_a_commit_may_carry() {
        let recorder = Recorder::default();
        for n in 0..MAX_TOOL_CALLS {
            assert!(!recorder.tool_call_limit_reached());
            assert!(recorder.tool_started(&format!("call-{n}"), "read_file", &json!({})));
        }
        assert!(recorder.tool_call_limit_reached());
        // The next call is refused and not recorded: the commit stays
        // within what the server takes.
        assert!(!recorder.tool_started("call-over", "read_file", &json!({})));
        let calls = recorder.tool_calls();
        assert_eq!(calls.0.len(), MAX_TOOL_CALLS);
        assert!(calls.get("call-over").is_none());
        let encoded: Value = serde_json::to_value(&calls).unwrap();
        assert_eq!(encoded.as_object().unwrap().len(), 512);
    }
}
