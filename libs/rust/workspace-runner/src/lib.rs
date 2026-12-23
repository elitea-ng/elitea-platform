//! The workspace runner (ADR-0034 decision 9).
//!
//! It runs inside the cloud executor's sandbox container, never in the
//! worker. The worker starts it with one of three subcommands, through the
//! sandbox helper protocol:
//!
//! * `unpack`: read a workspace archive (`elitea_agent_runtime::workspace_archive`)
//!   from stdin into the empty workspace, then record it as the commit
//!   `git_status`, `git_diff` and `git_log` compare against;
//! * `serve`: answer tool calls, one JSON object per line on stdin
//!   (`{"tool","call_id","args"}`), one JSON result per line on stdout, for
//!   the life of the turn;
//! * `pack`: write the workspace (without `.git`) to stdout as an archive.
//!
//! The tools are `elitea-local-tools`' own, at the `container` enforcement
//! level: the container is the boundary, so commands run unwrapped. The tool
//! set is [`WORKSPACE_TOOLS`]: `git_commit` is refused here too, the worker
//! commits at the end of the turn. No token, store route or credential is
//! ever passed to this process.

#![cfg_attr(
    not(test),
    deny(
        clippy::expect_used,
        clippy::panic,
        clippy::todo,
        clippy::unimplemented,
        clippy::unwrap_used
    )
)]

use std::path::{Path, PathBuf};
use std::sync::{Arc, OnceLock};

use async_trait::async_trait;
use elitea_agent_runtime::host::{ApprovalChannel, ApprovalOutcome, ApprovalRequest, HostError};
use elitea_agent_runtime::workspace_archive::{self, ArchiveError, ArchiveLimits, ArchiveStats};
use elitea_agent_runtime::workspace_tools::WORKSPACE_TOOLS;
use elitea_local_tools::approvals::{
    MemoryChoices, PAYLOAD_KEY, RulesEngine, ToolCall, Verdict, WorkspaceSettings,
};
use elitea_local_tools::git::HARDENING;
use elitea_local_tools::policy::{LocalWorkPolicy, SandboxMode};
use elitea_local_tools::session::{LocalSession, SessionConfig};
use elitea_local_tools::shell::ShellConfig;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::io::{AsyncBufRead, AsyncBufReadExt as _, AsyncWrite, AsyncWriteExt as _};

/// One request line may be at most this long (a `write_file` of a large
/// file included).
pub const MAX_REQUEST_LINE_BYTES: usize = 32 * 1024 * 1024;

/// What the worker decides for one run (from the effective policy).
#[derive(Clone, Debug, Default, Deserialize, Eq, PartialEq)]
#[serde(deny_unknown_fields, default)]
pub struct RunnerPolicy {
    pub shell: bool,
    pub network: bool,
    pub command_allow: Vec<String>,
    pub command_deny: Vec<String>,
}

/// Where the runner works.
#[derive(Clone, Debug)]
pub struct RunnerConfig {
    /// The workspace volume (`/workspace`).
    pub root: PathBuf,
    /// Scratch for the session (checkpoint data, `TMPDIR`), outside the
    /// workspace.
    pub data_dir: PathBuf,
    pub policy: RunnerPolicy,
    /// The thread's harvested env (contract 6.4), for `run_command` and `run_tests` only.
    /// Read from the first stdin line, never from the process environment
    /// or the arguments.
    pub env: Vec<(String, String)>,
}

/// The `serve --env-stdin` handshake: the first line is `{"env":{...}}`.
///
/// # Errors
///
/// The line is not that object.
pub fn parse_env_line(line: &str) -> Result<Vec<(String, String)>, String> {
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Handshake {
        env: std::collections::BTreeMap<String, String>,
    }
    serde_json::from_str::<Handshake>(line)
        .map(|handshake| handshake.env.into_iter().collect())
        .map_err(|_| "runner.bad_env_handshake".to_owned())
}

/// The call ids a person approved through the server's HITL interrupt
/// (ADR-0034 decision 9): the worker sends `"approved": true` on the
/// request line of exactly the call the approval names, never from model
/// arguments. One runner process serves one turn, so a process-wide set is
/// the turn's set.
static APPROVED: std::sync::Mutex<Vec<String>> = std::sync::Mutex::new(Vec::new());

fn approved(call_id: &str) -> bool {
    APPROVED
        .lock()
        .is_ok_and(|approved| approved.iter().any(|seen| seen == call_id))
}

/// The approval channel of a cloud run.
///
/// The project setting already decided the network (decision 9: network
/// use is not an escaping action in the cloud), and the container is the
/// boundary for `full-access`. So a command the rules ask about only for
/// those reasons is approved. A destructive or escaping command (the
/// ADR-0029 addendum item 3 list, [`classify_command`]) is asked by the
/// worker as a server HITL interrupt BEFORE it is sent here; it arrives
/// approved, and is run. Anything else the rules ask about is deferred,
/// which the tool reports to the model as waiting for approval.
#[derive(Default)]
pub struct CloudPrompt {
    engine: OnceLock<Arc<RulesEngine>>,
}

impl CloudPrompt {
    fn bind(&self, engine: Arc<RulesEngine>) {
        let _ = self.engine.set(engine);
    }
}

#[async_trait]
impl ApprovalChannel for CloudPrompt {
    async fn request(&self, request: ApprovalRequest) -> Result<ApprovalOutcome, HostError> {
        let call = request
            .payload
            .get(PAYLOAD_KEY)
            .cloned()
            .and_then(|value| serde_json::from_value::<ToolCall>(value).ok());
        if let (Some(engine), Some(call)) = (self.engine.get(), call)
            && call.tool.runs_commands()
        {
            let mut contained = call.clone();
            contained.network = false;
            if contained.sandbox == Some(SandboxMode::FullAccess) {
                contained.sandbox = Some(SandboxMode::WorkspaceWrite);
            }
            let policy = engine.policy();
            if (!call.network || policy.network)
                && (approved(&request.subject)
                    || engine.decide(&contained).verdict == Verdict::Allow)
            {
                return Ok(ApprovalOutcome::Decided {
                    action: "approve".to_owned(),
                    value: json!({
                        "reason": "the project's cloud policy allows this; the container confines it"
                    }),
                });
            }
        }
        Ok(ApprovalOutcome::Deferred)
    }
}

/// The stable code of a workspace the serve session cannot open.
pub const WORKSPACE_UNAVAILABLE: &str = "runner.workspace_unavailable";

/// Open the local-tools session over the workspace, at the container level.
///
/// # Errors
///
/// [`WORKSPACE_UNAVAILABLE`]: the workspace cannot be resolved or opened
/// (the cause is not reported: it can name paths).
pub fn open_session(config: &RunnerConfig) -> Result<Arc<LocalSession>, String> {
    let prompt = Arc::new(CloudPrompt::default());
    let shell = shell_config(config)?;
    let session = LocalSession::open(SessionConfig {
        // The pod has no cache directory: spills stay under the data dir.
        spill_dir: None,
        root: config.root.clone(),
        session_id: "cloud".to_owned(),
        policy: LocalWorkPolicy {
            allowed: true,
            shell: config.policy.shell,
            max_sandbox_mode: SandboxMode::FullAccess,
            network: config.policy.network,
            command_allow: config.policy.command_allow.clone(),
            command_deny: config.policy.command_deny.clone(),
            path_deny: Vec::new(),
            local_index: false,
            // The runner is the cloud destination, not a device that may hand
            // work off to the cloud (ADR-0034 decision 11).
            cloud_handoff: false,
            index_local_embeddings: false,
            index_remote_embeddings: false,
            index_model_mirror_url: String::new(),
            // Stdio MCP servers are the person's, on their device: never in
            // the cloud executor (#1230).
            local_mcp: false,
            // The memory tools are not workspace tools: the cloud host
            // offers them over its own `MemoryStore` (#1233).
            memory_write: false,
            // The cloud executor attaches the web toolkits as ordinary
            // toolkits; they are no workspace tools.
            web: false,
            host_intel: false,
            // Computer use is the desktop's, attended only (ADR-0047
            // decisions 2 and 8): a cloud thread has no computer tools.
            computer_use: false,
            computer_use_apps_allow: Vec::new(),
            computer_use_apps_deny: Vec::new(),
            // The browser pane is the desktop's (ADR-0048); the cloud browser
            // is ADR-0049's own session, never a workspace tool.
            browser: false,
            browser_agent: false,
            browser_allow_domains: Vec::new(),
            browser_deny_domains: Vec::new(),
            browser_http: false,
            browser_private_network: false,
            folder_trust: false,
            full_auto: false,
        },
        settings: WorkspaceSettings::default(),
        choices: Arc::new(MemoryChoices::default()),
        prompt: Arc::clone(&prompt) as Arc<dyn ApprovalChannel>,
        data_dir: config.data_dir.clone(),
        shell: Some(shell),
        deny_read: Vec::new(),
        app_id: None,
        budgets: elitea_local_tools::budget::Budgets::default(),
        documents: elitea_local_tools::document::Documents::default(),
    })
    .map_err(|_| WORKSPACE_UNAVAILABLE.to_owned())?;
    prompt.bind(Arc::clone(session.rules()));
    Ok(session)
}

/// The shell settings of the runner's session: a container host whose
/// build caches live on the workspace volume (see
/// [`ShellConfig::container_cache_dir`]).
///
/// # Errors
///
/// [`WORKSPACE_UNAVAILABLE`]: the workspace root cannot be resolved.
pub fn shell_config(config: &RunnerConfig) -> Result<ShellConfig, String> {
    let mut shell = ShellConfig::new(config.data_dir.join("tmp"));
    shell.sandbox.container = true;
    // A cloud turn's tool calls end with the turn and nobody watches a
    // terminal there: `run_command` stays foreground-only, and the
    // `process_*` tools are not offered (#1223).
    shell.background_processes = false;
    // The worker pushes for a cloud turn: no `git_push` here (it is not in
    // `WORKSPACE_TOOLS`), and `git push` in `run_command` is not pointed at
    // it.
    shell.host_push = false;
    shell.sandbox.container_env =
        elitea_local_tools::sandbox::ContainerEnv::new(config.env.clone());
    // The workspace volume's top directory is not owned by the runner's uid
    // in a Kubernetes Pod (see [`baseline_git_args`]): the agent's own git
    // through `run_command` trusts exactly this root.
    shell.sandbox.git_safe_directory = Some(
        elitea_local_tools::sandbox::git_trust_root(&config.root)
            .map_err(|_| WORKSPACE_UNAVAILABLE.to_owned())?,
    );
    // The dependency and build caches: on the workspace volume, inside
    // `.git` (not in the checkout, not in the archive), not in the small
    // memory-backed `/tmp`.
    shell.cache_dir = ShellConfig::container_cache_dir(&config.root);
    Ok(shell)
}

/// The environment a workspace command runs with in this runner, as the
/// session would hand it: what the image's smoke test runs its builds with.
///
/// # Errors
///
/// [`WORKSPACE_UNAVAILABLE`]: the workspace root cannot be resolved.
pub fn command_environment(config: &RunnerConfig) -> Result<Vec<(String, String)>, String> {
    Ok(elitea_local_tools::shell::process_environment(
        &shell_config(config)?,
        false,
    ))
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    tool: String,
    call_id: String,
    #[serde(default)]
    args: Value,
    /// The worker's HITL approval of this exact call.
    #[serde(default)]
    approved: bool,
}

/// `{"classify": {"command": "...", "cwd": "..."}}`: would this command be
/// asked about? The worker's pre-dispatch question (ADR-0034 decision 9).
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Classify {
    classify: ClassifyArgs,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ClassifyArgs {
    command: String,
    #[serde(default)]
    cwd: Option<String>,
}

/// Whether a person must approve `command` in the cloud: the ADR-0029
/// addendum item 3 list (recursive deletes, history rewrites and forced git,
/// pushes and publishes, privilege, writes outside the workspace), as
/// `elitea_local_tools::classify` reads it. Network use and full access are
/// not asked about: the project setting decided the first, the container
/// confines the second.
#[must_use]
pub fn classify_command(root: &Path, command: &str, cwd: Option<&str>) -> Value {
    use elitea_local_tools::classify::{Place, Risk, assess};
    let cwd = cwd
        .filter(|cwd| {
            Path::new(cwd)
                .components()
                .all(|component| matches!(component, std::path::Component::Normal(_)))
        })
        .map_or_else(|| root.to_path_buf(), |cwd| root.join(cwd));
    match assess(command, Place { root, cwd: &cwd }) {
        Risk::Routine => json!({"ask": false}),
        Risk::Destructive(reason) => json!({"ask": true, "reason": reason}),
    }
}

/// Answer one request line.
pub async fn handle_line(session: &Arc<LocalSession>, line: &str) -> Value {
    if let Ok(Classify { classify }) = serde_json::from_str::<Classify>(line) {
        return classify_command(
            session.workspace().root(),
            &classify.command,
            classify.cwd.as_deref(),
        );
    }
    let request: Request = match serde_json::from_str(line) {
        Ok(request) => request,
        Err(_) => {
            return json!({"status": "error", "code": "runner.bad_request", "message": "the request is not a tool call"});
        }
    };
    if !WORKSPACE_TOOLS.iter().any(|spec| spec.name == request.tool) {
        return json!({
            "status": "error",
            "code": "denied",
            "message": format!("`{}` is not available in the cloud workspace", request.tool),
        });
    }
    if request.approved
        && let Ok(mut approved) = APPROVED.lock()
    {
        approved.push(request.call_id.clone());
    }
    let answer = session
        .call(&request.tool, &request.call_id, request.args)
        .await;
    if let Ok(mut approved) = APPROVED.lock() {
        approved.retain(|seen| *seen != request.call_id);
    }
    answer
}

/// The tools that can grow the workspace.
const MUTATING_TOOLS: &[&str] = &[
    "run_command",
    "run_tests",
    "write_file",
    "edit_file",
    "multi_edit",
    "apply_patch",
];
/// The tools refused while the workspace is over its cap: `run_command`
/// stays, so the agent can remove what it made.
const GROWING_TOOLS: &[&str] = &["write_file", "edit_file", "multi_edit", "apply_patch"];

/// The bytes the workspace holds on its volume (every file, `.git`
/// included: it is on the same volume), symlinks not followed.
#[must_use]
pub fn workspace_usage(root: &Path) -> u64 {
    let mut total: u64 = 0;
    let mut stack = vec![root.to_path_buf()];
    while let Some(directory) = stack.pop() {
        let Ok(entries) = std::fs::read_dir(&directory) else {
            continue;
        };
        for entry in entries.flatten() {
            let Ok(metadata) = std::fs::symlink_metadata(entry.path()) else {
                continue;
            };
            if metadata.is_dir() {
                stack.push(entry.path());
            } else {
                total = total.saturating_add(metadata.len());
            }
        }
    }
    total
}

/// The workspace cap of one run (ADR-0034 decision 5: the declared
/// unpacked size plus build headroom). On Docker the named volume cannot be
/// sized by the local driver, so the runner enforces it: after every tool
/// that can grow the tree, and before `pack`.
#[derive(Clone, Debug)]
pub struct WorkspaceCap {
    pub root: PathBuf,
    pub max_bytes: u64,
}

impl WorkspaceCap {
    /// `Err((used, max))` when over.
    ///
    /// # Errors
    ///
    /// The workspace holds more than the cap.
    pub fn check(&self) -> Result<u64, (u64, u64)> {
        let used = workspace_usage(&self.root);
        if used > self.max_bytes {
            Err((used, self.max_bytes))
        } else {
            Ok(used)
        }
    }
}

fn over_cap_notice(used: u64, max: u64) -> String {
    format!(
        "The workspace holds {used} bytes, over its cap of {max} bytes. Remove files (for example build outputs) before the turn ends: an oversized workspace is not saved."
    )
}

/// Answer one request line under the workspace cap.
pub async fn handle_line_capped(
    session: &Arc<LocalSession>,
    cap: Option<&WorkspaceCap>,
    line: &str,
) -> Value {
    let tool = serde_json::from_str::<Value>(line)
        .ok()
        .and_then(|value| value.get("tool").and_then(Value::as_str).map(str::to_owned));
    let Some(cap) = cap else {
        return handle_line(session, line).await;
    };
    let tool = tool.unwrap_or_default();
    if GROWING_TOOLS.contains(&tool.as_str())
        && let Err((used, max)) = cap.check()
    {
        return json!({
            "status": "error",
            "code": "workspace_too_large",
            "message": over_cap_notice(used, max),
        });
    }
    let mut answer = handle_line(session, line).await;
    if MUTATING_TOOLS.contains(&tool.as_str())
        && let Err((used, max)) = cap.check()
        && let Some(object) = answer.as_object_mut()
    {
        object.insert(
            "workspace_over_cap".to_owned(),
            json!({"bytes": used, "cap": max}),
        );
        object.insert(
            "notice".to_owned(),
            Value::String(over_cap_notice(used, max)),
        );
    }
    answer
}

/// Serve tool calls, one request line then its answer line, until stdin
/// closes.
///
/// # Errors
///
/// Reading or writing the streams failed.
pub async fn serve<R, W>(session: Arc<LocalSession>, input: R, output: W) -> std::io::Result<()>
where
    R: AsyncBufRead + Unpin,
    W: AsyncWrite + Unpin,
{
    serve_capped(session, None, input, output).await
}

/// [`serve`] under a workspace cap.
///
/// # Errors
///
/// Reading or writing the streams failed.
pub async fn serve_capped<R, W>(
    session: Arc<LocalSession>,
    cap: Option<WorkspaceCap>,
    input: R,
    output: W,
) -> std::io::Result<()>
where
    R: AsyncBufRead + Unpin,
    W: AsyncWrite + Unpin,
{
    match serve_lazy(move || Ok(session), cap, input, output).await {
        Ok(()) => Ok(()),
        Err(ServeError::Io(error)) => Err(error),
        Err(ServeError::Open(code)) => Err(std::io::Error::other(code)),
    }
}

/// Why [`serve_lazy`] ended in failure.
#[derive(Debug)]
pub enum ServeError {
    /// Reading or writing the streams failed.
    Io(std::io::Error),
    /// The session could not be opened (its stable code).
    Open(String),
}

/// [`serve_capped`], opening the session at the first request instead of at
/// start-up.
///
/// The session decides once, when it opens, whether the workspace is a git
/// work tree (git checkpoints) or not (copy checkpoints), and `unpack` is
/// what creates the repository. The supervisor starts the serve and unpack
/// execs on separate tasks, so serve may begin before or after unpack; the
/// worker sends its first request only once unpack has finished, so opening
/// there makes the checkpoint kind the same in either order (#4022). A
/// stream that closes before any request never opens a session.
///
/// # Errors
///
/// [`ServeError::Open`]: the session could not open at the first request.
/// The caller exits with its code, which the worker reads from the exec's
/// exit. Or [`ServeError::Io`].
pub async fn serve_lazy<R, W>(
    open: impl FnOnce() -> Result<Arc<LocalSession>, String>,
    cap: Option<WorkspaceCap>,
    input: R,
    mut output: W,
) -> Result<(), ServeError>
where
    R: AsyncBufRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let mut open = Some(open);
    let mut session: Option<Arc<LocalSession>> = None;
    let mut lines = input.lines();
    while let Some(line) = lines.next_line().await.map_err(ServeError::Io)? {
        let answer = if line.len() > MAX_REQUEST_LINE_BYTES {
            json!({"status": "error", "code": "runner.request_too_large", "message": "the request is too large"})
        } else {
            if session.is_none()
                && let Some(open) = open.take()
            {
                match open() {
                    Ok(opened) => {
                        // One turn per runner: its first change takes the one
                        // checkpoint.
                        opened.begin_turn("cloud turn");
                        session = Some(opened);
                    }
                    // No answer line: the runner exits with the code on stderr,
                    // and the worker reads the exit (a typed runner failure),
                    // not a made-up tool result.
                    Err(code) => {
                        return Err(ServeError::Open(code));
                    }
                }
            }
            let Some(session) = session.as_ref() else {
                return Err(ServeError::Open(WORKSPACE_UNAVAILABLE.to_owned()));
            };
            // One request, then its answer. stdin closing while a call runs
            // (the worker stopped waiting for it: a take back's wrap-up)
            // cancels the call, and dropping it kills the command's process
            // group, so nothing writes to the workspace after the worker
            // packs it. A line before the answer is not the worker either.
            let call = handle_line_capped(session, cap.as_ref(), &line);
            tokio::pin!(call);
            tokio::select! {
                biased;
                answer = &mut call => answer,
                _ = lines.next_line() => return Ok(()),
            }
        };
        let mut encoded = serde_json::to_vec(&answer).unwrap_or_else(|_| b"{}".to_vec());
        encoded.push(b'\n');
        output.write_all(&encoded).await.map_err(ServeError::Io)?;
        output.flush().await.map_err(ServeError::Io)?;
    }
    Ok(())
}

/// Read the archive on `input` into the (empty) workspace and record it as
/// the baseline commit the git tools compare against.
///
/// # Errors
///
/// A refused archive (its code), or git failing ([`GIT_BASELINE_FAILED`]).
pub fn unpack(
    input: &mut dyn std::io::Read,
    root: &Path,
    limits: ArchiveLimits,
) -> Result<ArchiveStats, String> {
    let stats = workspace_archive::read_tree(input, root, limits)
        .map_err(|error: ArchiveError| error.code().to_owned())?;
    git_baseline(root)?;
    Ok(stats)
}

/// [`pack`], refused (`runner.workspace_too_large`) when the workspace is
/// over its cap.
///
/// # Errors
///
/// Over the cap, or as [`pack`].
pub fn pack_capped(
    root: &Path,
    output: &mut dyn std::io::Write,
    limits: ArchiveLimits,
    cap: Option<&WorkspaceCap>,
) -> Result<ArchiveStats, String> {
    if let Some(cap) = cap
        && cap.check().is_err()
    {
        return Err("runner.workspace_too_large".to_owned());
    }
    pack(root, output, limits)
}

/// Write the workspace, without `.git`, to `output`.
///
/// # Errors
///
/// A tree that cannot be moved.
pub fn pack(
    root: &Path,
    output: &mut dyn std::io::Write,
    limits: ArchiveLimits,
) -> Result<ArchiveStats, String> {
    workspace_archive::write_tree(root, output, limits).map_err(|error| error.code().to_owned())
}

/// The one stable code every baseline failure reports (git's own stderr is
/// never forwarded: it can quote paths of the person's tree).
pub const GIT_BASELINE_FAILED: &str = "runner.git_baseline_failed";

/// The argv (after `git`) of one baseline git call in `root` (canonical).
///
/// The local tools' own [`HARDENING`] (no hooks, fsmonitor, pager, signing,
/// credential helper, protocols), the cloud executor's identity, and
/// `safe.directory=<root>`: in a Kubernetes run Pod the workspace volume's
/// top directory is an emptyDir the kubelet creates owned by root (group
/// 10001 through `fsGroup`), not by the runner's uid, so git refuses the
/// repository as of "dubious ownership" without it. Exactly this root,
/// never `*`; the command line is a protected scope git honours it from.
/// (The image sets `GIT_CONFIG_NOSYSTEM=1` and the root filesystem is
/// read-only, so no system or global gitconfig can carry it.)
#[must_use]
pub fn baseline_git_args(root: &Path, args: &[&str]) -> Vec<String> {
    let mut words: Vec<String> = HARDENING.iter().map(|word| (*word).to_owned()).collect();
    words.extend(
        [
            "-c",
            "user.name=Elitea cloud executor",
            "-c",
            "user.email=cloud-executor@elitea.invalid",
            "-c",
        ]
        .map(str::to_owned),
    );
    words.push(format!("safe.directory={}", root.display()));
    words.extend(args.iter().map(|arg| (*arg).to_owned()));
    words
}

/// `git init` and one commit of the checkout, with no hook, no global or
/// system config, and no signing. Inside the container only.
fn git_baseline(root: &Path) -> Result<(), String> {
    let root = elitea_local_tools::sandbox::git_trust_root(root)
        .map_err(|_| GIT_BASELINE_FAILED.to_owned())?;
    let git = |args: &[&str]| -> Result<(), String> {
        let status = std::process::Command::new("git")
            .args(baseline_git_args(&root, args))
            .current_dir(&root)
            .env_remove("GIT_DIR")
            .env_remove("GIT_WORK_TREE")
            .env("GIT_CONFIG_NOSYSTEM", "1")
            .env("GIT_CONFIG_GLOBAL", "/dev/null")
            .env("GIT_TERMINAL_PROMPT", "0")
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .status()
            .map_err(|_| GIT_BASELINE_FAILED.to_owned())?;
        if status.success() {
            Ok(())
        } else {
            Err(GIT_BASELINE_FAILED.to_owned())
        }
    };
    git(&["init", "-q", "-b", "main"])?;
    git(&["add", "-A"])?;
    git(&[
        "commit",
        "-q",
        "--allow-empty",
        "--no-verify",
        "-m",
        "Elitea cloud checkout",
    ])
}

#[cfg(test)]
mod tests {
    use std::path::Path;

    use super::{
        RunnerConfig, RunnerPolicy, WORKSPACE_UNAVAILABLE, baseline_git_args, command_environment,
        open_session,
    };

    /// A workspace that cannot be opened is one stable code, never the
    /// cause's text (which can name paths).
    #[test]
    fn an_unopenable_workspace_is_a_stable_code() {
        let dir = tempfile::tempdir().expect("dir");
        let error = open_session(&RunnerConfig {
            root: dir.path().join("missing"),
            data_dir: dir.path().join("data"),
            policy: RunnerPolicy::default(),
            env: Vec::new(),
        })
        .err()
        .expect("refused");
        assert_eq!(error, WORKSPACE_UNAVAILABLE);
    }

    /// The runner's commands keep their caches on the workspace volume, in
    /// `.git` (outside the checkout and the archive), once the workspace is
    /// a repository; this is the environment the image's smoke test uses.
    #[test]
    fn command_caches_live_in_git_of_the_workspace() {
        let dir = tempfile::tempdir().expect("dir");
        let root = dir.path().join("ws");
        std::fs::create_dir_all(root.join(".git")).expect("repository");
        let config = RunnerConfig {
            root: root.clone(),
            data_dir: dir.path().join("data"),
            policy: RunnerPolicy::default(),
            env: Vec::new(),
        };
        let cache = root
            .canonicalize()
            .expect("root")
            .join(".git")
            .join("elitea-cache");
        let env = command_environment(&config).expect("environment");
        let value = |name: &str| {
            env.iter()
                .find(|(key, _)| key == name)
                .map(|(_, value)| value.clone())
        };
        let under =
            |name: &str| value(name).is_some_and(|v| v.starts_with(&*root.to_string_lossy()));
        for name in [
            "GOCACHE",
            "GOMODCACHE",
            "GOTMPDIR",
            "CARGO_HOME",
            "npm_config_cache",
        ] {
            assert!(
                under(name),
                "{name}={:?}, cache {}",
                value(name),
                cache.display()
            );
            assert!(value(name).is_some_and(|v| v.contains("/.git/elitea-cache/")));
        }
    }

    /// The baseline trusts exactly the workspace root, and the trust comes
    /// before the subcommand (a `-c` after it would be an argument).
    #[test]
    fn baseline_git_trusts_exactly_the_workspace_root() {
        let argv = baseline_git_args(Path::new("/workspace"), &["add", "-A"]);
        let at = argv
            .iter()
            .position(|word| word == "safe.directory=/workspace")
            .expect("safe.directory");
        assert_eq!(argv[at - 1], "-c");
        assert!(at < argv.iter().position(|word| word == "add").expect("add"));
        assert!(!argv.iter().any(|word| word == "safe.directory=*"));
        assert_eq!(&argv[argv.len() - 2..], ["add", "-A"]);
        assert_eq!(
            &argv[..elitea_local_tools::git::HARDENING.len()],
            elitea_local_tools::git::HARDENING
        );
    }
}
