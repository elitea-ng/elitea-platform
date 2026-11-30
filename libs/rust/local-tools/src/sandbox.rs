//! The OS sandbox commands run under (ADR-0029 decision 4).
//!
//! | OS | Mechanism | Reported enforcement |
//! |---|---|---|
//! | macOS | Seatbelt: `/usr/bin/sandbox-exec -p <profile>` with a profile generated per command ([`seatbelt`]) | `full`: writes confined, `.git` read-only, credentials and `path_deny` unreadable, network denied (loopback included) |
//! | Linux, `bwrap` installed and usable | bubblewrap ([`bubblewrap`]): a read-only bind of `/`, the writable roots bound read-write, every `.git` found bound read-only, credentials and `path_deny` masked, a private network namespace when the network is off (UDP, raw and abstract sockets included), well-known pathname sockets (`/run/user`, Docker) masked; the walk is cached per session until a write | `full`; `partial` past 20 000 directories (`path_deny` matches and `.git` entries past the cap are not masked: the result carries [`BWRAP_TRUNCATED_GAPS`] and the session asks for the command), where commands that may write are **refused** unless the host sets [`SandboxConfig::allow_partial`]. A host-given `bwrap` path is probed like the well-known ones |
//! | Linux, Landlock only | a re-executed helper (`sandbox::landlock`, Linux builds only) that the host binary dispatches to; ABI 3 (truncate) required, ABI 4 (TCP) required when the network is off, abstract-socket scoping when the kernel has it | `partial`: Landlock cannot keep `.git` read-only under a writable root, cannot deny reads under `/` (so **credentials, the desktop app's data and `path_deny` files are not hidden**), has no UDP or pathname-socket rules. **Refused** unless the host sets [`SandboxConfig::allow_partial`]; when it does, every such command is asked ([`Prepared::hides_denied`] is false) and each result carries [`LANDLOCK_GAPS`] |
//! | Windows | none yet (#1828: the crate builds and runs there; a restricted-token or `AppContainer` sandbox is not written). A command that needs confinement is **refused** unless the host sets [`SandboxConfig::allow_unenforced`]; when it does, the command runs unconfined, its result says `none`, and the session asks for it ([`Prepared::hides_denied`] is false). Full access with the network on needs no sandbox and runs | `none` |
//! | A container the host set [`SandboxConfig::container`] for (the cloud executor's workspace runner, ADR-0034 decision 9) | none in the process: the container is the confinement boundary (its own file system, no credentials, the network the project allows), so commands run unwrapped | `container` |
//!
//! What every confined command gets, whatever the mode:
//!
//! * **`.git` is read-only** at any depth and in any case under the
//!   [`SandboxRequest::git_roots`]: hooks, config, `commondir`, the object
//!   store and the refs are where code and checkpoints live, and the host
//!   runs git there.
//! * **The session's deny list is unreadable** ([`crate::deny::DenyList`]):
//!   [`credential_paths`] (SSH, cloud, git and browser credentials, the
//!   keychains), the host app's own data (the directories it resolved, and
//!   those under its identifier: the stored sign-in, other workspaces'
//!   history, checkpoints and indexes), the session's data directory, and
//!   the workspace's `path_deny` files. Metadata stays visible (`ls` of the
//!   parent, `git status`); contents do not. A writable root inside a denied
//!   directory (the session's temporary directory) is opened again. The
//!   keychain's mach services are not reachable unless the host allows it.
//!   Where the sandbox chosen for a command cannot hide them
//!   ([`Prepared::hides_denied`]), the session asks for that command.
//! * **No listening sockets** when the network is allowed, unless the host
//!   allows it, or the command asked for [`SandboxRequest::loopback`]
//!   (listening on `127.0.0.1` / `::1` only).
//!
//! **Loopback** ([`SandboxRequest::loopback`], #1223: a dev server and the
//! `curl` that checks it). With the network off, a loopback command may
//! listen on and connect to the loopback addresses and nothing else:
//!
//! | Sandbox | What `loopback` allows |
//! |---|---|
//! | Seatbelt | `network-bind` / `network-inbound` on a local `localhost` address and `network-outbound` to a remote `localhost` one: the host's own loopback, so a server one command started is reachable from another loopback command; every other address stays denied |
//! | bubblewrap | nothing more: the command keeps its private network namespace, whose own `lo` is up, so its processes reach each other over loopback but neither the host's loopback nor another command's ([`loopback_scoped`] is true) |
//! | Landlock alone | Landlock's TCP rules are by port, not address: a loopback command gets TCP unrestricted. [`loopback_scoped`] is false, so the session asks for every such command |
//! | Container | the container's own network: nothing changes |
//!
//! **Named hosts** ([`SandboxRequest::network_proxy`], #3005: an allow rule
//! the person wrote that lists `hosts` or grants a login). The sandbox
//! cannot filter by host name, so the command reaches one loopback port,
//! the per-command filtering proxy's ([`crate::egress_proxy`]), and the
//! proxy admits only the listed hosts:
//!
//! | Sandbox | What `network_proxy` allows |
//! |---|---|
//! | Seatbelt | `network-outbound` to `localhost:<port>` only: no other address, no DNS, no listening |
//! | bubblewrap, Landlock, Windows, container | refused ([`scoped_network_supported`] is false): the private network namespace cannot reach the host's loopback, Landlock filters by port only, Windows has no sandbox. The rule grants nothing there, so such calls are asked as before |
//!
//! [`SandboxMode::FullAccess`] with the network on is no sandbox at all and
//! reports [`Enforcement::None`].
//!
//! **Host** ([`SandboxRequest::host`], ADR-0061 decision 5c): a command in a
//! folder the person trusted runs as their own process on every platform:
//!
//! | OS | What `host` does | Reported enforcement |
//! |---|---|---|
//! | macOS, Linux, Windows | no wrapper, the network on, the person's login-shell environment ([`crate::host_env`]); the session's deny list is not hidden ([`Prepared::hides_denied`] is false), output is redacted ([`crate::redact`]). Not in a container: the container is the boundary there | `none` |
//!
//! When a mode needs confinement the machine cannot give, [`prepare`]
//! refuses ([`ErrorCode::SandboxUnavailable`]) unless the host opted into
//! running unenforced; the result always states the enforcement level, so
//! the UI can show it.

use std::path::{Path, PathBuf};

use serde::Serialize;

use crate::error::{ErrorCode, ToolError, ToolResult};
use crate::policy::SandboxMode;

/// How much of the requested confinement the OS enforces.
#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Enforcement {
    Full,
    Partial,
    None,
    /// The process runs inside a dedicated container that is itself the
    /// boundary (ADR-0034 decision 9): nothing is wrapped around the command.
    Container,
}

impl Enforcement {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Full => "full",
            Self::Partial => "partial",
            Self::None => "none",
            Self::Container => "container",
        }
    }
}

/// What a Landlock-only result says it does not enforce: the reason such a
/// command is asked ([`Prepared::hides_denied`] is false).
pub const LANDLOCK_GAPS: &str = "Landlock only (no bubblewrap): credentials, the desktop app's \
     data (stored sign-in, history, other workspaces) and path_deny files are NOT hidden from \
     this command; .git is not read-only under the workspace; UDP and pathname sockets are not \
     blocked";

/// What a bubblewrap result says when its walk stopped at
/// [`bubblewrap::MAX_WALK_DIRS`]: the reason such a command is asked.
pub const BWRAP_TRUNCATED_GAPS: &str = "the workspace has more directories than the sandbox \
     walks: path_deny files and .git entries past the walk's cap are NOT hidden or protected \
     from this command";

/// What one command may do.
#[derive(Clone, Debug, Default, Eq, PartialEq)]
#[allow(clippy::struct_excessive_bools)] // independent switches
pub struct SandboxRequest {
    pub mode: SandboxMode,
    pub network: bool,
    /// Canonical directories writable in [`SandboxMode::WorkspaceWrite`]:
    /// the workspace root and the session's temporary directory.
    pub writable_roots: Vec<PathBuf>,
    /// Canonical paths under a writable root that stay read-only.
    pub protected: Vec<PathBuf>,
    /// Canonical directories under which every `.git` entry (file or
    /// directory, at any depth, in any case) and its whole subtree stay
    /// read-only, whatever the mode: the workspace.
    pub git_roots: Vec<PathBuf>,
    /// Canonical files or directories whose contents cannot be read or
    /// written (their metadata stays visible). A final component ending in
    /// `*` matches every name with that prefix (`~/.config/elitea*`).
    pub deny_paths: Vec<PathBuf>,
    /// `path_deny` globs (see [`crate::workspace::Workspace::open`]), denied
    /// like [`Self::deny_paths`] under [`Self::deny_root`].
    pub deny_globs: Vec<String>,
    /// The canonical workspace root the globs are relative to.
    pub deny_root: Option<PathBuf>,
    /// More canonical roots the globs are denied under, each relative to
    /// itself: the session's additional folders ([`crate::read_roots`]),
    /// readable like the rest of the file system but for what `path_deny`
    /// names.
    pub deny_glob_roots: Vec<PathBuf>,
    /// Canonical directories inside a denied one whose contents stay
    /// readable (not writable unless also a writable root): host git's view
    /// of a task worktree, which lives in the host's data directory.
    pub readable_roots: Vec<PathBuf>,
    /// With the network on: may the command listen for connections.
    pub allow_listen: bool,
    /// May the command listen on and connect to the loopback addresses
    /// (with the network off: those only; with it on: listening on them
    /// too). See the module's loopback table.
    pub loopback: bool,
    /// May the command reach the keychain's services.
    pub allow_keychain: bool,
    /// With the network off: the one loopback port the command may connect
    /// to, the host's filtering proxy for a rule's `hosts`
    /// ([`crate::egress_proxy`], #3005). Only where
    /// [`scoped_network_supported`]; [`prepare`] refuses it elsewhere,
    /// even when unenforced commands are allowed.
    pub network_proxy: Option<u16>,
    /// Run on the host (ADR-0061 decision 5c): the folder is trusted, so
    /// the command runs as the person's own process, unwrapped, with the
    /// network, reporting [`Enforcement::None`]. Set by the session only,
    /// from the folder's trust; the model cannot ask for it. Not
    /// [`Self::is_unconfined`]: a host command never hides what the session
    /// denies ([`Prepared::hides_denied`] is false), so every guard that
    /// applies to an unconfined command still applies to it.
    pub host: bool,
}

/// Whether this platform's sandbox can keep a command's network to the
/// filtering proxy's one loopback port: Seatbelt (macOS) can. bubblewrap's
/// private network namespace cannot reach the host's loopback, Landlock
/// filters TCP by port only, and Windows has no sandbox (#1828): there a
/// rule's `hosts` and `credential` never apply.
#[must_use]
pub const fn scoped_network_supported() -> bool {
    cfg!(target_os = "macos")
}

impl SandboxRequest {
    /// A request with only a mode and the network switch; nothing denied.
    #[must_use]
    pub fn new(mode: SandboxMode, network: bool) -> Self {
        Self {
            mode,
            network,
            ..Self::default()
        }
    }

    /// Whether this request needs no confinement at all.
    #[must_use]
    pub fn is_unconfined(&self) -> bool {
        self.mode == SandboxMode::FullAccess && self.network && !self.host
    }
}

/// Credentials a command never needs to read, under `home` (as given; the
/// [`crate::deny::DenyList`] adds the resolved spellings): SSH and GPG
/// keys, cloud and container credentials, git credentials, the keychains,
/// browser profiles (cookies and saved passwords) and Elitea's own CLI
/// configuration. Caches and toolchains (`~/.cargo`, `~/.npm`,
/// `~/.rustup`) stay readable. A host app's own directories are not here:
/// the host names them ([`crate::deny::app_paths`] from its identifier,
/// and the directories it resolved).
#[must_use]
pub fn credential_paths(home: &Path) -> Vec<PathBuf> {
    const RELATIVE: &[&str] = &[
        ".ssh",
        ".gnupg",
        ".aws",
        ".azure",
        ".config/gcloud",
        ".kube",
        ".docker/config.json",
        ".netrc",
        ".git-credentials",
        ".config/git/credentials",
        ".config/gh",
        ".config/hub",
        ".cargo/credentials",
        ".cargo/credentials.toml",
        ".pypirc",
        ".terraform.d/credentials.tfrc.json",
        ".password-store",
        ".local/share/keyrings",
        ".config/elitea*",
        ".mozilla",
        ".config/google-chrome",
        ".config/chromium",
        ".config/BraveSoftware",
        ".config/microsoft-edge",
        "Library/Keychains",
        "Library/Cookies",
        "Library/Safari",
        "Library/Application Support/Google/Chrome",
        "Library/Application Support/Chromium",
        "Library/Application Support/BraveSoftware",
        "Library/Application Support/Microsoft Edge",
        "Library/Application Support/Firefox",
        "Library/Application Support/Arc",
        "Library/Application Support/Vivaldi",
        "Library/Application Support/com.operasoftware.Opera",
        "Library/Application Support/elitea*",
        // Windows (#1828): under the profile's `AppData`. Every system
        // lists them, as it lists `Library` on Linux: a profile copied or
        // mounted elsewhere keeps them.
        "AppData/Roaming/GitHub CLI",
        "AppData/Roaming/gcloud",
        "AppData/Roaming/Docker",
        "AppData/Roaming/Microsoft/Credentials",
        "AppData/Roaming/Microsoft/Protect",
        "AppData/Roaming/Microsoft/Crypto",
        "AppData/Local/Microsoft/Credentials",
        "AppData/Roaming/Mozilla",
        "AppData/Local/Google/Chrome",
        "AppData/Local/Chromium",
        "AppData/Local/BraveSoftware",
        "AppData/Local/Microsoft/Edge",
        "AppData/Local/Vivaldi",
        "AppData/Roaming/Opera Software",
        "AppData/Roaming/elitea*",
        "AppData/Local/elitea*",
    ];
    RELATIVE
        .iter()
        .map(|relative| home.join(relative))
        .collect()
}

/// The host's sandbox settings.
#[derive(Clone, Debug, Default, Eq, PartialEq)]
pub struct SandboxConfig {
    /// Linux: the executable that dispatches `landlock::HELPER_FLAG` to
    /// `landlock::run_if_requested` (normally the host binary itself).
    /// Without it, nothing is enforced on Linux.
    pub linux_helper: Option<PathBuf>,
    /// Run commands even when the requested confinement cannot be enforced
    /// at all. Off: such commands are refused.
    pub allow_unenforced: bool,
    /// Linux: run under partial enforcement, where full is not possible:
    /// without a usable bubblewrap, under the Landlock helper (see the
    /// module table); with bubblewrap, in a workspace too large to walk
    /// for every `.git` and `path_deny` match (a command that may write is
    /// otherwise refused). Off: such commands are refused.
    pub allow_partial: bool,
    /// Linux: the `bwrap` executable. `None`: `/usr/bin/bwrap`,
    /// `/usr/local/bin/bwrap` or `/bin/bwrap`, if one works on this kernel
    /// (unprivileged user namespaces). Never looked up on `PATH`.
    pub bubblewrap: Option<PathBuf>,
    /// The session's cache of what bubblewrap masks (see
    /// [`bubblewrap::MaskCache`]); clones share it.
    pub masks: bubblewrap::MaskCache,
    /// The host runs inside a dedicated sandbox container (the cloud
    /// executor's workspace runner, ADR-0034): the container is the
    /// confinement boundary, so commands run unwrapped and report
    /// [`Enforcement::Container`]. Never set on a desktop: there the process
    /// shares the machine with the person's credentials.
    pub container: bool,
    /// With [`Self::container`]: the handed-off thread's harvested env
    /// (ADR-0034 decision 5 amendment), added to workspace commands only
    /// (requests with [`SandboxRequest::git_roots`], which `run_command`
    /// builds and host git does not). Empty everywhere else.
    pub container_env: ContainerEnv,
    /// With [`Self::container`]: the one directory a workspace command's
    /// git may trust although another user owns it (`safe.directory`), the
    /// workspace root as [`git_trust_root`] resolves it. A Kubernetes run
    /// Pod's workspace volume is an emptyDir whose top the kubelet creates
    /// owned by root, so git refuses it as of "dubious ownership".
    ///
    /// Workspace commands (`run_command`, so an agent's own `git status`)
    /// get it through `GIT_CONFIG_COUNT` ([`Self::git_trust_env`]), with
    /// every other `GIT_CONFIG_*` dropped. The image sets
    /// `GIT_CONFIG_NOSYSTEM=1` and has a read-only root filesystem, so a
    /// system or global gitconfig cannot carry it. Host git does not need
    /// it: it pins `GIT_DIR`, and git checks ownership only when it
    /// discovers a repository.
    ///
    /// Ignored unless [`Self::container`] is set: the desktop keeps git's
    /// ownership check (a repository someone else owns is exactly what it
    /// must not trust). `None` everywhere else.
    pub git_safe_directory: Option<PathBuf>,
}

/// The workspace root as git must name it in `safe.directory`: canonical,
/// since git compares the resolved path. Fails closed: a root that cannot
/// be resolved is not trusted (no fallback to the spelling given).
///
/// # Errors
///
/// The root does not exist or cannot be resolved.
pub fn git_trust_root(root: &Path) -> std::io::Result<PathBuf> {
    crate::sys::canonicalize(root)
}

/// Whether `name` is an environment variable that adds git config
/// (`GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_<n>`, `GIT_CONFIG_VALUE_<n>`,
/// `GIT_CONFIG_PARAMETERS`): dropped wherever the trust env is set, so a
/// stale `KEY_1` or a `COUNT` from elsewhere cannot ride along with it.
#[must_use]
pub fn is_git_config_env(name: &str) -> bool {
    name == "GIT_CONFIG_COUNT"
        || name == "GIT_CONFIG_PARAMETERS"
        || name.starts_with("GIT_CONFIG_KEY_")
        || name.starts_with("GIT_CONFIG_VALUE_")
}

impl SandboxConfig {
    /// [`Self::git_safe_directory`], when it applies (in a container only).
    #[must_use]
    pub fn trusted_git_directory(&self) -> Option<&Path> {
        self.git_safe_directory
            .as_deref()
            .filter(|_| self.container)
    }

    /// The environment that makes a workspace command's git trust
    /// [`Self::trusted_git_directory`] (empty when none applies). Callers
    /// drop every other [`is_git_config_env`] variable first.
    #[must_use]
    pub fn git_trust_env(&self) -> Vec<(String, String)> {
        self.trusted_git_directory()
            .map(|root| {
                vec![
                    ("GIT_CONFIG_COUNT".to_owned(), "1".to_owned()),
                    ("GIT_CONFIG_KEY_0".to_owned(), "safe.directory".to_owned()),
                    ("GIT_CONFIG_VALUE_0".to_owned(), root.display().to_string()),
                ]
            })
            .unwrap_or_default()
    }
}

/// Environment values a container host adds to its workspace commands.
/// `Debug` prints the names only: the values are secrets.
#[derive(Clone, Default, Eq, PartialEq)]
pub struct ContainerEnv(std::sync::Arc<Vec<(String, String)>>);

impl ContainerEnv {
    /// Names must be `[A-Za-z_][A-Za-z0-9_]*`; others are dropped.
    #[must_use]
    pub fn new(vars: Vec<(String, String)>) -> Self {
        Self(std::sync::Arc::new(
            vars.into_iter()
                .filter(|(name, value)| {
                    let mut bytes = name.bytes();
                    bytes
                        .next()
                        .is_some_and(|first| first.is_ascii_alphabetic() || first == b'_')
                        && bytes.all(|byte| byte.is_ascii_alphanumeric() || byte == b'_')
                        && !value.contains('\0')
                })
                .collect(),
        ))
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }
}

impl std::fmt::Debug for ContainerEnv {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_list()
            .entries(self.0.iter().map(|(name, _)| name))
            .finish()
    }
}

/// A command ready to spawn: the program, its arguments, and what the
/// sandbox around it enforces.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct Prepared {
    pub program: PathBuf,
    pub args: Vec<String>,
    pub enforcement: Enforcement,
    /// What the enforcement leaves out, when it is not obvious from the
    /// level ([`LANDLOCK_GAPS`], [`BWRAP_TRUNCATED_GAPS`]).
    pub note: Option<&'static str>,
    /// Whether the sandbox chosen for this command hides everything the
    /// request denies ([`SandboxRequest::deny_paths`] and `path_deny`). When
    /// it does not (no sandbox, Landlock alone, a bubblewrap walk cut at its
    /// cap), the command is not fully confined: the session asks for it
    /// every time.
    pub hides_denied: bool,
}

/// Whether `prepared` keeps a [`SandboxRequest::loopback`] command to the
/// loopback addresses: Seatbelt, bubblewrap and a container do; Landlock
/// alone and no sandbox do not (the session then asks for every such
/// command).
#[must_use]
pub fn loopback_scoped(prepared: &Prepared) -> bool {
    match prepared.enforcement {
        Enforcement::Full | Enforcement::Container => true,
        Enforcement::Partial => prepared.note != Some(LANDLOCK_GAPS),
        Enforcement::None => false,
    }
}

fn unwrapped(argv: &[String], enforcement: Enforcement) -> ToolResult<Prepared> {
    let (program, rest) = argv
        .split_first()
        .ok_or_else(|| ToolError::invalid("an empty command"))?;
    Ok(Prepared {
        program: PathBuf::from(program),
        args: rest.to_vec(),
        enforcement,
        note: None,
        hides_denied: false,
    })
}

/// Wrap `argv` in this OS's sandbox for `request`.
///
/// # Errors
///
/// [`ErrorCode::SandboxUnavailable`] when confinement is needed, none can
/// be enforced, and the host did not allow running unenforced.
pub fn prepare(
    request: &SandboxRequest,
    argv: &[String],
    config: &SandboxConfig,
) -> ToolResult<Prepared> {
    if request.network_proxy.is_some()
        && (request.network || config.container || !scoped_network_supported())
    {
        // A command limited to named hosts never runs with more network
        // than that: not unwrapped, not with the network on, not in a
        // container (whose network the project sets).
        return Err(ToolError::new(
            ErrorCode::SandboxUnavailable,
            "this machine's sandbox cannot limit a command's network to named hosts \
             (macOS only for now); nothing ran",
        ));
    }
    if config.container {
        // The container holds only the workspace, a scratch directory and
        // no credential; what a request denies is not there to hide.
        if argv.is_empty() {
            return Err(ToolError::invalid("an empty command"));
        }
        let mut prepared = if config.container_env.is_empty() || request.git_roots.is_empty() {
            unwrapped(argv, Enforcement::Container)?
        } else {
            // A workspace command gets the thread's env through env(1); the
            // runner's own process environment never holds it.
            // With the workspace root trusted, the harvested env cannot add
            // git config of its own: env(1) would set it after the command's
            // trust env and could replace `safe.directory`.
            let trusted = config.trusted_git_directory().is_some();
            let mut wrapped: Vec<String> = config
                .container_env
                .0
                .iter()
                .filter(|(name, _)| !(trusted && is_git_config_env(name)))
                .map(|(name, value)| format!("{name}={value}"))
                .collect();
            // env(1) reads every leading NAME=value word as an assignment
            // (BSD env has no `--` after them): a program named like one is
            // refused rather than run as something else.
            if argv[0].contains('=') {
                return Err(ToolError::invalid("a program name cannot contain `=`"));
            }
            wrapped.extend(argv.iter().cloned());
            Prepared {
                program: PathBuf::from("/usr/bin/env"),
                args: wrapped,
                enforcement: Enforcement::Container,
                note: None,
                hides_denied: true,
            }
        };
        prepared.hides_denied = true;
        return Ok(prepared);
    }
    if request.host {
        // A trusted folder's command (ADR-0061 decision 5c): the person's
        // own process, the same on every platform. A grant's command never
        // gets here (the session keeps it sandboxed with its grant).
        if request.network_proxy.is_some() {
            return Err(ToolError::new(
                ErrorCode::SandboxUnavailable,
                "a command limited to named hosts never runs on the host; nothing ran",
            ));
        }
        return unwrapped(argv, Enforcement::None);
    }
    if request.is_unconfined() {
        // Full access with the network on: nothing is confined.
        return unwrapped(argv, Enforcement::None);
    }
    match platform_prepare(request, argv, config)? {
        Some(prepared) => Ok(prepared),
        // No sandbox here after all (no `sandbox-exec`): a command limited
        // to named hosts is refused even where unenforced commands run.
        None if request.network_proxy.is_some() => Err(ToolError::new(
            ErrorCode::SandboxUnavailable,
            "the sandbox that limits a command's network to named hosts is not available \
             on this machine; nothing ran",
        )),
        None if config.allow_unenforced => unwrapped(argv, Enforcement::None),
        None => Err(ToolError::new(
            ErrorCode::SandboxUnavailable,
            format!(
                "the {} sandbox{} cannot be enforced on this machine",
                request.mode.as_str(),
                if request.network {
                    ""
                } else {
                    " without network"
                }
            ),
        )),
    }
}

#[cfg(target_os = "macos")]
#[allow(clippy::unnecessary_wraps)] // one signature on every OS; Linux can fail
fn platform_prepare(
    request: &SandboxRequest,
    argv: &[String],
    _config: &SandboxConfig,
) -> ToolResult<Option<Prepared>> {
    const SANDBOX_EXEC: &str = "/usr/bin/sandbox-exec";
    if !std::path::Path::new(SANDBOX_EXEC).is_file() {
        return Ok(None);
    }
    let (profile, params) = seatbelt::profile(request);
    let mut wrapped = vec!["-p".to_owned(), profile];
    for (name, value) in params {
        wrapped.push("-D".to_owned());
        wrapped.push(format!("{name}={value}"));
    }
    wrapped.push("--".to_owned());
    wrapped.extend(argv.iter().cloned());
    Ok(Some(Prepared {
        program: PathBuf::from(SANDBOX_EXEC),
        args: wrapped,
        enforcement: Enforcement::Full,
        note: None,
        hides_denied: true,
    }))
}

#[cfg(target_os = "linux")]
fn platform_prepare(
    request: &SandboxRequest,
    argv: &[String],
    config: &SandboxConfig,
) -> ToolResult<Option<Prepared>> {
    if let Some(bwrap) = bubblewrap::usable(config) {
        let masks = config.masks.discover(request);
        return bubblewrap::prepared(bwrap, request, &masks, config, argv).map(Some);
    }
    let Some(helper) = &config.linux_helper else {
        return Ok(None);
    };
    if !config.allow_partial {
        return Err(ToolError::new(
            ErrorCode::SandboxUnavailable,
            "only Landlock is available here, which cannot keep .git read-only, hide \
             credentials and the desktop app's data, or block UDP; install bubblewrap (bwrap) \
             or allow partial enforcement",
        ));
    }
    Ok(Some(Prepared {
        program: helper.clone(),
        args: landlock::helper_args(request, argv)?,
        enforcement: Enforcement::Partial,
        note: Some(LANDLOCK_GAPS),
        hides_denied: false,
    }))
}

/// Windows (and any other system): no sandbox, so `None`, and [`prepare`]
/// refuses a command that needs confinement unless the host allowed
/// unenforced commands. Fail closed: never run unconfined silently.
#[cfg(not(any(target_os = "macos", target_os = "linux")))]
#[allow(clippy::unnecessary_wraps)]
fn platform_prepare(
    _request: &SandboxRequest,
    _argv: &[String],
    _config: &SandboxConfig,
) -> ToolResult<Option<Prepared>> {
    Ok(None)
}

/// macOS Seatbelt profiles.
///
/// Written for this crate; the shape follows the public approach of
/// sandboxing CLI agents with `sandbox-exec` (deny by default, allow reads,
/// allow writes under parameterised roots, keep sub-paths read-only with
/// `require-not`, network as a separate switch). Later rules win, so the
/// denials come after the allowances. Paths and the regular expressions
/// built from them travel as `-D` parameters, never spliced into the
/// profile text, so no path can change the profile's meaning.
pub mod seatbelt {
    use std::fmt::Write as _;
    use std::path::{Path, PathBuf};

    use unicode_normalization::UnicodeNormalization;

    use super::SandboxRequest;
    use crate::policy::SandboxMode;

    /// Services nearly every command-line program looks up (user and group
    /// names, logging, notifications, certificate trust, preferences). Not
    /// the keychain (`com.apple.SecurityServer`): see
    /// [`KEYCHAIN_SERVICES`].
    const MACH_SERVICES: &[&str] = &[
        "com.apple.system.opendirectoryd.libinfo",
        "com.apple.system.opendirectoryd.membership",
        "com.apple.system.notification_center",
        "com.apple.system.logger",
        "com.apple.logd",
        "com.apple.diagnosticd",
        "com.apple.trustd.agent",
        "com.apple.cfprefsd.daemon",
        "com.apple.cfprefsd.agent",
        "com.apple.coreservices.launchservicesd",
        "com.apple.lsd.mapdb",
        "com.apple.CoreServices.coreservicesd",
        "com.apple.PowerManagement.control",
    ];

    /// The keychain and credential services, only when the host allows it.
    pub const KEYCHAIN_SERVICES: &[&str] = &[
        "com.apple.SecurityServer",
        "com.apple.securityd.xpc",
        "com.apple.security.agent",
        "com.apple.secd",
        "com.apple.security.keychain-circle-notification",
    ];

    /// Name resolution, only when the network is allowed.
    const DNS_SERVICES: &[&str] = &["com.apple.dnssd.service", "com.apple.mDNSResponder"];

    const BASE: &str = r#"(version 1)
(deny default)

; processes: run and signal programs inside this sandbox
(allow process-exec)
(allow process-fork)
(allow signal (target same-sandbox))
(allow process-info* (target same-sandbox))

; reads, except the denials below
(allow file-read*)
(allow sysctl-read)
(allow user-preference-read)
(allow ipc-posix-sem)
(allow ipc-posix-shm)

; terminals and the usual device files
(allow pseudo-tty)
(allow file-ioctl (literal "/dev/tty") (literal "/dev/ptmx") (regex #"^/dev/ttys[0-9]+$"))
(allow file-write-data
  (literal "/dev/null")
  (literal "/dev/zero")
  (literal "/dev/tty")
  (literal "/dev/dtracehelper")
  (literal "/dev/ptmx")
  (regex #"^/dev/ttys[0-9]+$")
  (regex #"^/dev/fd/[0-9]+$"))
"#;

    fn mach_lookup(services: &[&str]) -> String {
        let mut out = "(allow mach-lookup".to_owned();
        for service in services {
            let _ = write!(out, "\n  (global-name \"{service}\")");
        }
        out.push_str(")\n");
        out
    }

    /// One character as a POSIX extended regular expression literal.
    fn push_literal(out: &mut String, c: char) {
        match c {
            '^' | '\\' | '[' | ']' => {
                out.push('\\');
                out.push(c);
            }
            '.' | '*' | '+' | '?' | '(' | ')' | '|' | '{' | '}' | '$' => {
                out.push('[');
                out.push(c);
                out.push(']');
            }
            _ => out.push(c),
        }
    }

    /// `text` as a regular expression matching exactly it.
    #[must_use]
    pub fn escape(text: &str) -> String {
        let mut out = String::new();
        for c in text.chars() {
            push_literal(&mut out, c);
        }
        out
    }

    /// One glob character as a regular expression: both cases when
    /// `fold_case`, and both Unicode normal forms (APFS keeps names as they
    /// were written, NFC or NFD).
    fn push_glob_char(out: &mut String, c: char, fold_case: bool) {
        let mut forms: Vec<String> = Vec::new();
        let mut add = |form: String| {
            if !form.is_empty() && !forms.contains(&form) {
                forms.push(form);
            }
        };
        let variants: Vec<String> = if fold_case {
            vec![
                c.to_string(),
                c.to_lowercase().collect(),
                c.to_uppercase().collect(),
            ]
        } else {
            vec![c.to_string()]
        };
        for variant in variants {
            add(variant.nfc().collect());
            add(variant.nfd().collect());
        }
        let single = forms.iter().all(|form| form.chars().count() == 1);
        if forms.len() == 1 {
            for c in forms[0].chars() {
                push_literal(out, c);
            }
        } else if single
            && forms
                .iter()
                .all(|form| form.chars().all(char::is_alphanumeric))
        {
            out.push('[');
            for form in &forms {
                out.push_str(form);
            }
            out.push(']');
        } else {
            out.push('(');
            for (index, form) in forms.iter().enumerate() {
                if index > 0 {
                    out.push('|');
                }
                for c in form.chars() {
                    push_literal(out, c);
                }
            }
            out.push(')');
        }
    }

    /// A glob (the `globset` syntax `path_deny` uses) as a regular
    /// expression body over `/`-separated paths; `None` for a malformed one.
    #[must_use]
    pub fn glob_body(glob: &str, fold_case: bool) -> Option<String> {
        let chars: Vec<char> = glob.chars().collect();
        let mut out = String::new();
        let mut braces = 0usize;
        let mut index = 0usize;
        while index < chars.len() {
            let c = chars[index];
            match c {
                '*' if chars.get(index + 1) == Some(&'*') => {
                    index += 1;
                    if chars.get(index + 1) == Some(&'/') {
                        index += 1;
                        out.push_str("(.*/)?");
                    } else {
                        out.push_str(".*");
                    }
                }
                '*' => out.push_str("[^/]*"),
                '?' => out.push_str("[^/]"),
                '[' => {
                    let mut end = index + 1;
                    if matches!(chars.get(end), Some('!' | '^')) {
                        end += 1;
                    }
                    if chars.get(end) == Some(&']') {
                        end += 1;
                    }
                    while chars.get(end).is_some_and(|c| *c != ']') {
                        end += 1;
                    }
                    if end >= chars.len() {
                        return None;
                    }
                    out.push('[');
                    let mut inner = index + 1;
                    if matches!(chars.get(inner), Some('!' | '^')) {
                        out.push('^');
                        inner += 1;
                    }
                    for c in &chars[inner..end] {
                        if fold_case && c.is_alphabetic() {
                            out.extend(c.to_lowercase());
                            out.extend(c.to_uppercase());
                        } else {
                            out.push(*c);
                        }
                    }
                    out.push(']');
                    index = end;
                }
                '{' => {
                    braces += 1;
                    out.push('(');
                }
                ',' if braces > 0 => out.push('|'),
                '}' if braces > 0 => {
                    braces -= 1;
                    out.push(')');
                }
                '\\' => {
                    index += 1;
                    push_glob_char(&mut out, *chars.get(index)?, fold_case);
                }
                _ => push_glob_char(&mut out, c, fold_case),
            }
            index += 1;
        }
        (braces == 0).then_some(out)
    }

    /// The regular expression denying `pattern` (a `path_deny` entry) under
    /// `root`, and everything beneath what it matches.
    #[must_use]
    pub fn deny_glob_regex(root: &Path, pattern: &str, fold_case: bool) -> Option<String> {
        let normalised: String = pattern.nfc().collect();
        let trimmed = normalised.trim().trim_start_matches("./");
        if trimmed.is_empty() {
            return None;
        }
        let anchored = if trimmed.contains('/') {
            trimmed.trim_start_matches('/').to_owned()
        } else {
            format!("**/{trimmed}")
        };
        let body = glob_body(&anchored, fold_case)?;
        Some(format!(
            "^{}/{body}(/.*)?$",
            escape(&root.display().to_string())
        ))
    }

    /// The regular expression for every `.git` entry under `root`.
    #[must_use]
    pub fn git_regex(root: &Path) -> String {
        format!(
            "^{}/(.*/)?[.][gG][iI][tT](/|$)",
            escape(&root.display().to_string())
        )
    }

    /// A denied path as a filter: a subpath, or a name prefix when its last
    /// component ends with `*`.
    fn deny_filter(path: &Path, name: &str, params: &mut Vec<(String, String)>) -> String {
        let text = path.display().to_string();
        if let Some(prefix) = text.strip_suffix('*') {
            params.push((name.to_owned(), format!("^{}[^/]*(/|$)", escape(prefix))));
            format!("(regex (param \"{name}\"))")
        } else {
            params.push((name.to_owned(), text));
            format!("(subpath (param \"{name}\"))")
        }
    }

    /// Credentials, the host's data directory and `path_deny`: contents
    /// neither read nor written; then the readable roots and the writable
    /// roots inside a denied directory are opened again; then what is
    /// denied inside an opened root is denied again (SBPL: the last
    /// matching rule wins, so the opening would otherwise uncover it).
    fn push_denials(
        text: &mut String,
        params: &mut Vec<(String, String)>,
        request: &SandboxRequest,
    ) {
        // (filter, the denied path: `None` for a glob, which only matches
        // under the workspace root)
        let mut denied: Vec<(String, Option<&PathBuf>)> = Vec::new();
        for (index, path) in request.deny_paths.iter().enumerate() {
            denied.push((
                deny_filter(path, &format!("DENY_{index}"), params),
                Some(path),
            ));
        }
        if let Some(root) = &request.deny_root {
            for (index, pattern) in request.deny_globs.iter().enumerate() {
                if let Some(regex) =
                    deny_glob_regex(root, pattern, crate::workspace::CASE_INSENSITIVE_FS)
                {
                    let name = format!("DENY_GLOB_{index}");
                    denied.push((format!("(regex (param \"{name}\"))"), None));
                    params.push((name, regex));
                }
            }
        }
        // The additional folders: the same globs, relative to each.
        for (folder, root) in request.deny_glob_roots.iter().enumerate() {
            for (index, pattern) in request.deny_globs.iter().enumerate() {
                if let Some(regex) =
                    deny_glob_regex(root, pattern, crate::workspace::CASE_INSENSITIVE_FS)
                {
                    let name = format!("DENY_GLOB_ROOT_{folder}_{index}");
                    denied.push((format!("(regex (param \"{name}\"))"), None));
                    params.push((name, regex));
                }
            }
        }
        if !denied.is_empty() {
            text.push_str("\n; credentials and path_deny: contents neither read nor written\n(deny file-read-data file-write*");
            for (filter, _) in &denied {
                let _ = write!(text, "\n  {filter}");
            }
            text.push_str(")\n");
        }
        // A writable root inside a denied directory (the session's temporary
        // directory lives in the host's data directory) stays usable.
        let reopened: Vec<usize> = request
            .writable_roots
            .iter()
            .enumerate()
            .filter(|(_, root)| {
                request.deny_paths.iter().any(|path| {
                    let text = path.display().to_string();
                    text.strip_suffix('*').map_or_else(
                        || root.starts_with(path),
                        |prefix| root.display().to_string().starts_with(prefix),
                    )
                })
            })
            .map(|(index, _)| index)
            .collect();
        let mut opened: Vec<&PathBuf> = Vec::new();
        for (index, root) in request.readable_roots.iter().enumerate() {
            let name = format!("READABLE_ROOT_{index}");
            let _ = writeln!(
                text,
                "(allow file-read* file-read-data (subpath (param \"{name}\")))"
            );
            params.push((name, root.display().to_string()));
            opened.push(root);
        }
        for index in reopened {
            let _ = writeln!(
                text,
                "(allow file-read* file-read-data (subpath (param \"WRITABLE_ROOT_{index}\")))"
            );
            if request.mode == SandboxMode::WorkspaceWrite {
                let _ = writeln!(
                    text,
                    "(allow file-write* (subpath (param \"WRITABLE_ROOT_{index}\")))"
                );
            }
            opened.push(&request.writable_roots[index]);
        }
        if opened.is_empty() {
            return;
        }
        // Denied again: a glob (anchored under the workspace root, which
        // may be an opened root itself) and an entry inside an opened root,
        // never one that holds it (that would close the root again).
        let again: Vec<&str> = denied
            .iter()
            .filter(|(_, path)| {
                path.is_none_or(|path| {
                    opened.iter().any(|root| path.starts_with(root))
                        && !opened.iter().any(|root| root.starts_with(path))
                })
            })
            .map(|(filter, _)| filter.as_str())
            .collect();
        if !again.is_empty() {
            text.push_str("; what is denied inside an opened root stays denied\n(deny file-read-data file-write*");
            for filter in again {
                let _ = write!(text, "\n  {filter}");
            }
            text.push_str(")\n");
        }
    }

    /// The profile text and its `-D` parameters for `request`.
    #[must_use]
    pub fn profile(request: &SandboxRequest) -> (String, Vec<(String, String)>) {
        let mut text = BASE.to_owned();
        text.push_str(&mach_lookup(MACH_SERVICES));
        if request.allow_keychain {
            text.push_str("\n; the keychain, allowed by the host\n");
            text.push_str(&mach_lookup(KEYCHAIN_SERVICES));
        }
        let mut params = Vec::new();
        for (index, root) in request.writable_roots.iter().enumerate() {
            params.push((format!("WRITABLE_ROOT_{index}"), root.display().to_string()));
        }
        match request.mode {
            SandboxMode::ReadOnly => {
                text.push_str("\n; read-only: no writes beyond the devices above\n");
            }
            SandboxMode::FullAccess => {
                text.push_str("\n; full access to the file system\n(allow file-write*)\n");
            }
            SandboxMode::WorkspaceWrite => {
                text.push_str("\n; writes only under the workspace and the session's temporary directory\n(allow file-write*");
                for (index, root) in request.writable_roots.iter().enumerate() {
                    let name = format!("WRITABLE_ROOT_{index}");
                    let protected: Vec<_> = request
                        .protected
                        .iter()
                        .filter(|path| path.starts_with(root))
                        .collect();
                    if protected.is_empty() {
                        let _ = write!(text, "\n  (subpath (param \"{name}\"))");
                    } else {
                        let _ = write!(text, "\n  (require-all (subpath (param \"{name}\"))");
                        for (inner, path) in protected.iter().enumerate() {
                            let protected_name = format!("{name}_PROTECTED_{inner}");
                            let _ = write!(
                                text,
                                " (require-not (subpath (param \"{protected_name}\")))"
                            );
                            params.push((protected_name, path.display().to_string()));
                        }
                        text.push(')');
                    }
                }
                text.push_str(")\n");
            }
        }

        push_denials(&mut text, &mut params, request);

        if request.mode != SandboxMode::ReadOnly && !request.git_roots.is_empty() {
            text.push_str(
                "\n; every .git entry, any depth, any case: read-only\n(deny file-write*",
            );
            for (index, root) in request.git_roots.iter().enumerate() {
                let name = format!("GIT_ROOT_{index}");
                let _ = write!(text, "\n  (regex (param \"{name}\"))");
                params.push((name, git_regex(root)));
            }
            text.push_str(")\n");
        }

        if request.network {
            text.push_str("\n; network\n(allow network-outbound)\n(allow network-inbound)\n(allow system-socket)\n");
            text.push_str(&mach_lookup(DNS_SERVICES));
            if !request.allow_listen {
                text.push_str("; no listening sockets\n(deny network-bind)\n");
                if request.loopback {
                    text.push_str(concat!(
                        "; but on the loopback addresses (asked for)\n",
                        "(allow network-bind (local ip \"localhost:*\"))\n",
                    ));
                }
            }
        } else if let Some(port) = request.network_proxy {
            // No DNS and no listening: the proxy resolves the host, and
            // the command reaches nothing but its port.
            text.push_str(concat!(
                "\n; network limited to the host's filtering proxy (the rule's hosts):\n",
                "; one loopback port, nothing else\n",
                "(allow network-outbound (remote ip (param \"NETWORK_PROXY\")))\n",
            ));
            params.push(("NETWORK_PROXY".to_owned(), format!("localhost:{port}")));
        } else if request.loopback {
            text.push_str(concat!(
                "\n; no network but loopback (asked for): listen on and connect to\n",
                "; 127.0.0.1 and ::1, nothing else\n",
                "(allow network-bind (local ip \"localhost:*\"))\n",
                "(allow network-inbound (local ip \"localhost:*\"))\n",
                "(allow network-outbound (remote ip \"localhost:*\"))\n",
            ));
        } else {
            text.push_str(
                "\n; no network: every socket, loopback included, is denied by default\n",
            );
        }
        (text, params)
    }
}

/// Linux bubblewrap (`bwrap`): mount-namespace confinement, which unlike
/// Landlock can keep sub-paths of a writable root read-only and hide paths.
///
/// The argument builder is plain data, so it is tested on every OS; only
/// `usable` runs anything (Linux).
pub mod bubblewrap {
    use std::path::{Path, PathBuf};
    use std::sync::{Arc, Mutex};
    use std::time::{Duration, Instant};

    use super::{Enforcement, SandboxConfig, SandboxRequest};
    use crate::error::{ErrorCode, ToolError, ToolResult};
    use crate::policy::SandboxMode;
    use crate::workspace::{deny_globset, is_protected_name, nfc};

    /// Directories visited looking for `.git` entries and `path_deny`
    /// matches; past it the walk stops, and the masks are incomplete
    /// ([`Masks::truncated`]).
    pub const MAX_WALK_DIRS: usize = 20_000;

    /// How long cached masks are trusted without a write in between:
    /// bounds what the person changes outside the session (a new `.env`
    /// from their editor) going unmasked.
    pub const MASK_CACHE_TTL: Duration = Duration::from_secs(5);

    /// Whether `masks` give `request` full enforcement.
    ///
    /// # Errors
    ///
    /// [`ErrorCode::SandboxUnavailable`] when the walk stopped at its cap
    /// (some `.git` or `path_deny` match may be unmasked), the command may
    /// write, and the host did not allow partial enforcement.
    pub fn enforcement(
        request: &SandboxRequest,
        masks: &Masks,
        config: &SandboxConfig,
    ) -> ToolResult<Enforcement> {
        if !masks.truncated {
            return Ok(Enforcement::Full);
        }
        if request.mode != SandboxMode::ReadOnly && !config.allow_partial {
            return Err(ToolError::new(
                ErrorCode::SandboxUnavailable,
                format!(
                    "the workspace has more than {MAX_WALK_DIRS} directories, too many to find every \
                     .git and path_deny match to protect; run read-only, open a smaller folder, \
                     or allow partial enforcement"
                ),
            ));
        }
        Ok(Enforcement::Partial)
    }

    /// The command `argv` under bubblewrap `program` for `request`: full
    /// when the walk was complete; partial, not hiding everything denied
    /// and saying why, when it stopped at its cap.
    ///
    /// # Errors
    ///
    /// As [`enforcement`].
    pub fn prepared(
        program: PathBuf,
        request: &SandboxRequest,
        masks: &Masks,
        config: &SandboxConfig,
        argv: &[String],
    ) -> ToolResult<super::Prepared> {
        let enforcement = enforcement(request, masks, config)?;
        Ok(super::Prepared {
            program,
            args: args(request, masks, argv),
            enforcement,
            note: masks.truncated.then_some(super::BWRAP_TRUNCATED_GAPS),
            hides_denied: !masks.truncated,
        })
    }

    /// One session's last walk, reused until a write (the session calls
    /// [`MaskCache::invalidate`] after every change and command that may
    /// write), [`MASK_CACHE_TTL`], or a different request.
    #[derive(Clone, Default)]
    pub struct MaskCache(Arc<Mutex<CacheState>>);

    #[derive(Default)]
    struct CacheState {
        generation: u64,
        walks: usize,
        entry: Option<CacheEntry>,
    }

    struct CacheEntry {
        key: CacheKey,
        generation: u64,
        at: Instant,
        masks: Masks,
    }

    /// What a walk depends on: the git roots, the workspace, the globs, the
    /// denied paths and the additional folders.
    type CacheKey = (
        Vec<PathBuf>,
        Option<PathBuf>,
        Vec<String>,
        Vec<PathBuf>,
        Vec<PathBuf>,
    );

    impl std::fmt::Debug for MaskCache {
        fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("MaskCache")
        }
    }

    /// Settings compare equal whatever their caches hold.
    impl PartialEq for MaskCache {
        fn eq(&self, _other: &Self) -> bool {
            true
        }
    }

    impl Eq for MaskCache {}

    impl MaskCache {
        /// Something in the workspace may have changed: walk again.
        pub fn invalidate(&self) {
            if let Ok(mut state) = self.0.lock() {
                state.generation += 1;
            }
        }

        /// How many walks ran (tests).
        #[must_use]
        pub fn walks(&self) -> usize {
            self.0.lock().map_or(0, |state| state.walks)
        }

        /// [`Masks::discover`], from the cache when nothing changed.
        #[must_use]
        pub fn discover(&self, request: &SandboxRequest) -> Masks {
            self.discover_with_limit(request, MAX_WALK_DIRS)
        }

        /// [`Self::discover`] with a smaller walk cap (tests).
        #[doc(hidden)]
        #[must_use]
        pub fn discover_with_limit(&self, request: &SandboxRequest, limit: usize) -> Masks {
            if request.git_roots.is_empty() && request.deny_root.is_none() {
                // Nothing to walk (host git): cheap, and kept out of the
                // cache so it does not evict the workspace's walk.
                return Masks::discover_with_limit(request, limit);
            }
            let key = (
                request.git_roots.clone(),
                request.deny_root.clone(),
                request.deny_globs.clone(),
                request.deny_paths.clone(),
                request.deny_glob_roots.clone(),
            );
            let Ok(mut state) = self.0.lock() else {
                return Masks::discover_with_limit(request, limit);
            };
            if let Some(entry) = &state.entry
                && entry.key == key
                && entry.generation == state.generation
                && entry.at.elapsed() < MASK_CACHE_TTL
            {
                return entry.masks.clone();
            }
            let masks = Masks::discover_with_limit(request, limit);
            state.walks += 1;
            state.entry = Some(CacheEntry {
                key,
                generation: state.generation,
                at: Instant::now(),
                masks: masks.clone(),
            });
            masks
        }
    }

    /// Pathname sockets a command could talk to without the network:
    /// the session bus, agents, Docker.
    const SOCKET_DIRS: &[&str] = &["/run/user", "/var/run/user"];
    /// The existing directories of `candidates`, by their real path, each once.
    ///
    /// On most Linux hosts `/var/run` is a symlink to `/run`, so `/run/user`
    /// and `/var/run/user` are one directory. Masking both asks bwrap to
    /// create a tmpfs mount point under a path it reaches through the symlink
    /// it has just hidden behind the first mount, and it fails with
    /// `Can't mkdir /var/run/user`. A host with no `/var/run/user` at all has
    /// nothing to mask there. So each directory is resolved and masked once.
    #[must_use]
    pub fn socket_mask_dirs(candidates: &[&str]) -> Vec<PathBuf> {
        let mut dirs: Vec<PathBuf> = Vec::new();
        for candidate in candidates {
            let path = Path::new(candidate);
            if !path.is_dir() {
                continue;
            }
            let real = std::fs::canonicalize(path).unwrap_or_else(|_| path.to_path_buf());
            if !dirs.contains(&real) {
                dirs.push(real);
            }
        }
        dirs
    }

    /// The existing entries of `candidates` (socket files included), by their
    /// real path, each once. `/var/run/docker.sock` and `/run/docker.sock`
    /// are one file when `/var/run` is a symlink; bwrap cannot create the
    /// mount point for the second one through the symlink, so each real path
    /// is masked once and never through a symlinked parent.
    #[must_use]
    pub fn socket_mask_files(candidates: &[&str]) -> Vec<PathBuf> {
        let mut files: Vec<PathBuf> = Vec::new();
        for candidate in candidates {
            let path = Path::new(candidate);
            if !path.exists() {
                continue;
            }
            let real = std::fs::canonicalize(path).unwrap_or_else(|_| path.to_path_buf());
            if !files.contains(&real) {
                files.push(real);
            }
        }
        files
    }

    const SOCKET_FILES: &[&str] = &[
        "/var/run/docker.sock",
        "/run/docker.sock",
        "/run/podman/podman.sock",
    ];

    /// What [`args`] masks or keeps read-only, found on disk.
    #[derive(Clone, Debug, Default, Eq, PartialEq)]
    pub struct Masks {
        /// Existing `.git` entries under the git roots (read-only binds).
        pub git: Vec<PathBuf>,
        /// Existing directories to hide behind an empty tmpfs.
        pub hide_dirs: Vec<PathBuf>,
        /// Existing files to hide behind `/dev/null`.
        pub hide_files: Vec<PathBuf>,
        /// The walk stopped at its cap: matches past it are not masked.
        pub truncated: bool,
        /// Additional folders past their own cap, hidden whole (in
        /// `hide_dirs` too).
        pub hidden_folders: Vec<PathBuf>,
    }

    /// How one root is walked.
    struct Walk<'a> {
        /// Protect its `.git` entries.
        git: bool,
        deny: Option<&'a globset::GlobSet>,
        /// What the globs are relative to.
        glob_root: Option<&'a Path>,
    }

    /// Whether the sandbox can walk `folder` as an additional folder: at
    /// most [`MAX_WALK_DIRS`] directories. The host checks it when the
    /// folder is added; one that grows past it is hidden from sandboxed
    /// commands ([`Masks::hidden_folders`]).
    #[must_use]
    pub fn folder_fits(folder: &Path) -> bool {
        let walk = Walk {
            git: false,
            deny: None,
            glob_root: None,
        };
        let mut budget = MAX_WALK_DIRS;
        Masks::default().walk(folder, &walk, &mut budget)
    }

    impl Masks {
        /// Walk the request's roots for what it denies or protects.
        #[must_use]
        pub fn discover(request: &SandboxRequest) -> Self {
            Self::discover_with_limit(request, MAX_WALK_DIRS)
        }

        /// [`Self::discover`] visiting at most `limit` directories.
        #[must_use]
        pub fn discover_with_limit(request: &SandboxRequest, limit: usize) -> Self {
            let mut masks = Self::default();
            for path in &request.deny_paths {
                let text = path.display().to_string();
                if let Some(prefix) = text.strip_suffix('*') {
                    let prefix = Path::new(prefix);
                    let (Some(parent), Some(stem)) = (prefix.parent(), prefix.file_name()) else {
                        continue;
                    };
                    let stem = stem.to_string_lossy().into_owned();
                    for entry in std::fs::read_dir(parent).into_iter().flatten().flatten() {
                        if entry.file_name().to_string_lossy().starts_with(&stem) {
                            masks.hide(&entry.path());
                        }
                    }
                } else {
                    masks.hide(path);
                }
            }
            let deny = request
                .deny_root
                .as_ref()
                .and_then(|_| deny_globset(&request.deny_globs).ok());
            let mut roots: Vec<&PathBuf> = request.git_roots.iter().collect();
            if let Some(root) = &request.deny_root
                && !roots.contains(&root)
            {
                roots.push(root);
            }
            // The workspace's roots share `limit`.
            let mut budget = limit;
            for root in roots {
                let walk = Walk {
                    git: request.git_roots.contains(root),
                    deny: deny.as_ref(),
                    glob_root: request.deny_root.as_deref(),
                };
                if !masks.walk(root, &walk, &mut budget) {
                    masks.truncated = true;
                    break;
                }
            }
            // Each additional folder has its own `limit`, walked only for
            // the globs (it holds no writable `.git`). A folder past it is
            // hidden whole: the workspace's commands keep full enforcement.
            if let Some(deny) = deny.as_ref().filter(|_| !request.deny_globs.is_empty()) {
                for root in request
                    .deny_glob_roots
                    .iter()
                    .filter(|root| !request.git_roots.contains(root))
                {
                    let walk = Walk {
                        git: false,
                        deny: Some(deny),
                        glob_root: Some(root),
                    };
                    let mut folder = Self::default();
                    let mut budget = limit;
                    if folder.walk(root, &walk, &mut budget) {
                        masks.hide_dirs.extend(folder.hide_dirs);
                        masks.hide_files.extend(folder.hide_files);
                    } else {
                        masks.hide(root);
                        masks.hidden_folders.push(root.clone());
                    }
                }
            }
            masks.git.sort();
            masks.git.dedup();
            masks
        }

        /// Walk `root` as `walk` says, using up `budget` (one per directory);
        /// `false` when it ran out.
        fn walk(&mut self, root: &Path, walk: &Walk<'_>, budget: &mut usize) -> bool {
            let mut pending = vec![root.to_path_buf()];
            while let Some(dir) = pending.pop() {
                let Some(left) = budget.checked_sub(1) else {
                    return false;
                };
                *budget = left;
                for entry in std::fs::read_dir(&dir).into_iter().flatten().flatten() {
                    let path = entry.path();
                    let name = entry.file_name().to_string_lossy().into_owned();
                    let Ok(kind) = entry.file_type() else {
                        continue;
                    };
                    if walk.git && is_protected_name(&name) {
                        self.git.push(path);
                        continue;
                    }
                    if let (Some(deny), Some(glob_root)) = (walk.deny, walk.glob_root)
                        && let Ok(relative) = path.strip_prefix(glob_root)
                        && deny.is_match(nfc(&relative.to_string_lossy()))
                    {
                        self.hide(&path);
                        continue;
                    }
                    if kind.is_dir() {
                        pending.push(path);
                    }
                }
            }
            true
        }

        fn hide(&mut self, path: &Path) {
            match std::fs::symlink_metadata(path) {
                Ok(meta) if meta.is_dir() => self.hide_dirs.push(path.to_path_buf()),
                Ok(meta) if !meta.file_type().is_symlink() => {
                    self.hide_files.push(path.to_path_buf());
                }
                _ => {}
            }
        }
    }

    fn push(args: &mut Vec<String>, words: &[&str], path: &Path) {
        args.extend(words.iter().map(|word| (*word).to_owned()));
        let text = path.display().to_string();
        let repeat = words
            .first()
            .is_some_and(|flag| flag.ends_with("bind") || flag.ends_with("bind-try"));
        args.push(text.clone());
        if repeat {
            args.push(text);
        }
    }

    /// Hide the file `path` behind `/dev/null`.
    fn hide_file(args: &mut Vec<String>, path: &Path) {
        args.extend(["--ro-bind", "/dev/null"].map(str::to_owned));
        args.push(path.display().to_string());
    }

    /// The `bwrap` arguments that run `argv` under `request`.
    #[must_use]
    pub fn args(request: &SandboxRequest, masks: &Masks, argv: &[String]) -> Vec<String> {
        let mut out: Vec<String> = ["--die-with-parent", "--unshare-pid"]
            .iter()
            .map(|word| (*word).to_owned())
            .collect();
        if !request.network {
            out.push("--unshare-net".to_owned());
        }
        let root = Path::new("/");
        if request.mode == SandboxMode::FullAccess {
            push(&mut out, &["--bind"], root);
        } else {
            push(&mut out, &["--ro-bind"], root);
        }
        out.extend(["--dev", "/dev", "--proc", "/proc"].map(str::to_owned));
        if request.mode == SandboxMode::WorkspaceWrite {
            // bwrap cannot bind what does not exist (a lock file git
            // creates later): such a path stays read-only.
            for writable in request.writable_roots.iter().filter(|path| path.exists()) {
                push(&mut out, &["--bind"], writable);
            }
        }
        for dir in masks
            .hide_dirs
            .iter()
            .map(PathBuf::as_path)
            .chain(socket_mask_dirs(SOCKET_DIRS).iter().map(PathBuf::as_path))
        {
            push(&mut out, &["--tmpfs"], dir);
        }
        for file in masks
            .hide_files
            .iter()
            .map(PathBuf::as_path)
            .chain(socket_mask_files(SOCKET_FILES).iter().map(PathBuf::as_path))
        {
            hide_file(&mut out, file);
        }
        // A readable root inside a hidden directory (a task worktree, for
        // host git) and a writable root there (the session's temporary
        // directory, a task worktree's own folder) are bound again over the
        // mask; a writable one bound after a readable one wins.
        let mut rebound: Vec<&Path> = Vec::new();
        if request.mode != SandboxMode::FullAccess {
            for readable in &request.readable_roots {
                if masks.hide_dirs.iter().any(|dir| readable.starts_with(dir)) {
                    push(&mut out, &["--ro-bind"], readable);
                    rebound.push(readable);
                }
            }
            for writable in &request.writable_roots {
                if masks.hide_dirs.iter().any(|dir| writable.starts_with(dir)) {
                    let flag = if request.mode == SandboxMode::WorkspaceWrite {
                        "--bind"
                    } else {
                        "--ro-bind"
                    };
                    push(&mut out, &[flag], writable);
                    rebound.push(writable);
                }
            }
        }
        // Mounts stack, the last one wins: what is denied inside a root
        // bound again (`<worktree>/.env`, a deny-list entry inside it) is
        // masked again over that bind, or the bind would uncover it.
        // (Never a mask that holds a bound root: that would hide it again.)
        let inside = |path: &Path| {
            rebound.iter().any(|root| path.starts_with(root))
                && !rebound.iter().any(|root| root.starts_with(path))
        };
        for dir in masks.hide_dirs.iter().filter(|dir| inside(dir)) {
            push(&mut out, &["--tmpfs"], dir);
        }
        for file in masks.hide_files.iter().filter(|file| inside(file)) {
            hide_file(&mut out, file);
        }
        if request.mode != SandboxMode::ReadOnly {
            // `-try`: a protected path that does not exist (`commondir`,
            // `modules/`, `info/` in a fresh repository) or a `.git` gone
            // since the walk would otherwise stop bwrap from starting.
            for path in masks.git.iter().chain(&request.protected) {
                push(&mut out, &["--ro-bind-try"], path);
            }
        }
        out.push("--".to_owned());
        out.extend(argv.iter().cloned());
        out
    }

    /// Whether `bwrap` at `path` runs a confined `/bin/true` on this
    /// kernel (unprivileged user namespaces can be off).
    fn probe(path: &Path) -> bool {
        path.is_file()
            && std::process::Command::new(path)
                .args([
                    "--die-with-parent",
                    "--unshare-pid",
                    "--unshare-net",
                    "--ro-bind",
                    "/",
                    "/",
                    "--dev",
                    "/dev",
                    "--proc",
                    "/proc",
                    "--",
                    "/bin/true",
                ])
                .stdin(std::process::Stdio::null())
                .stdout(std::process::Stdio::null())
                .stderr(std::process::Stdio::null())
                .status()
                .is_ok_and(|status| status.success())
    }

    /// The `bwrap` to use, if it works here: the host's
    /// [`SandboxConfig::bubblewrap`] or the first well-known one, probed the
    /// same way either way (once per path).
    #[must_use]
    pub fn usable(config: &super::SandboxConfig) -> Option<PathBuf> {
        use std::collections::HashMap;
        use std::sync::OnceLock;
        static FOUND: OnceLock<Option<PathBuf>> = OnceLock::new();
        static EXPLICIT: OnceLock<Mutex<HashMap<PathBuf, bool>>> = OnceLock::new();
        if let Some(explicit) = &config.bubblewrap {
            let probed = EXPLICIT.get_or_init(Mutex::default);
            let works = probed
                .lock()
                .ok()
                .and_then(|known| known.get(explicit).copied());
            let works = works.unwrap_or_else(|| {
                let works = probe(explicit);
                if let Ok(mut known) = probed.lock() {
                    known.insert(explicit.clone(), works);
                }
                works
            });
            return works.then(|| explicit.clone());
        }
        FOUND
            .get_or_init(|| {
                ["/usr/bin/bwrap", "/usr/local/bin/bwrap", "/bin/bwrap"]
                    .iter()
                    .map(PathBuf::from)
                    .find(|path| probe(path))
            })
            .clone()
    }
}

/// Linux Landlock, applied in a helper process before `exec`.
///
/// Landlock restricts the calling thread, so it must run in the child
/// between `fork` and `exec`. Doing that from `pre_exec` needs `unsafe`,
/// which this workspace forbids; instead the host binary is re-executed
/// with [`HELPER_FLAG`](landlock::HELPER_FLAG), restricts itself
/// (single-threaded, at the top of `main`) and `exec`s the command. The
/// host calls [`run_if_requested`](landlock::run_if_requested) first thing
/// in `main` and passes its own path as
/// [`SandboxConfig::linux_helper`].
#[cfg(target_os = "linux")]
pub mod landlock {
    use std::ffi::OsString;
    use std::os::unix::process::CommandExt;
    use std::path::PathBuf;

    use landlock::{
        ABI, Access, AccessFs, AccessNet, CompatLevel, Compatible, Ruleset, RulesetAttr,
        RulesetCreatedAttr, RulesetStatus, Scope, path_beneath_rules,
    };

    use super::SandboxRequest;
    use crate::error::{ToolError, ToolResult};
    use crate::policy::SandboxMode;

    /// The first argument that turns the host binary into the helper.
    pub const HELPER_FLAG: &str = "--elitea-landlock-exec";

    /// The exit status when the sandbox cannot be applied.
    pub const EXIT_UNAVAILABLE: i32 = 125;

    /// The highest ABI this code asks for; what a kernel lacks beyond the
    /// minimums below is best effort.
    const TARGET_ABI: ABI = ABI::V6;

    /// File-system rules need ABI 3 (truncate is controlled); without it a
    /// read-only file could still be truncated.
    const MIN_FS_ABI: ABI = ABI::V3;

    /// Denying the network needs ABI 4 (TCP bind and connect).
    const MIN_NET_ABI: ABI = ABI::V4;

    /// The helper's arguments: flag, mode, network, roots, `--`, argv.
    ///
    /// # Errors
    ///
    /// When a root is not UTF-8.
    pub fn helper_args(request: &SandboxRequest, argv: &[String]) -> ToolResult<Vec<String>> {
        let mut helper = vec![
            HELPER_FLAG.to_owned(),
            request.mode.as_str().to_owned(),
            // Landlock's TCP rules cannot name an address: loopback is TCP
            // unrestricted (the session asks for every such command).
            if request.network || request.loopback {
                "net"
            } else {
                "no-net"
            }
            .to_owned(),
        ];
        for root in &request.writable_roots {
            helper.push(
                root.to_str()
                    .ok_or_else(|| ToolError::invalid("a writable root is not UTF-8"))?
                    .to_owned(),
            );
        }
        helper.push("--".to_owned());
        helper.extend(argv.iter().cloned());
        Ok(helper)
    }

    fn restrict(
        mode: SandboxMode,
        network: bool,
        roots: &[PathBuf],
    ) -> Result<RulesetStatus, landlock::RulesetError> {
        // The minimums are hard requirements: an older kernel fails here and
        // the command is refused, rather than run less confined than
        // reported.
        let mut ruleset = Ruleset::default();
        if mode != SandboxMode::FullAccess {
            ruleset = ruleset
                .set_compatibility(CompatLevel::HardRequirement)
                .handle_access(AccessFs::from_all(MIN_FS_ABI))?
                .set_compatibility(CompatLevel::BestEffort)
                .handle_access(AccessFs::from_all(TARGET_ABI))?;
        }
        if !network {
            ruleset = ruleset
                .set_compatibility(CompatLevel::HardRequirement)
                .handle_access(AccessNet::from_all(MIN_NET_ABI))?
                .set_compatibility(CompatLevel::BestEffort)
                .scope(Scope::from_all(TARGET_ABI))?;
        }
        let mut created = ruleset.create()?;
        if mode != SandboxMode::FullAccess {
            created =
                created.add_rules(path_beneath_rules(["/"], AccessFs::from_read(TARGET_ABI)))?;
            created = created.add_rules(path_beneath_rules(
                [
                    "/dev/null",
                    "/dev/zero",
                    "/dev/tty",
                    "/dev/ptmx",
                    "/dev/pts",
                ],
                AccessFs::from_all(TARGET_ABI),
            ))?;
            if mode == SandboxMode::WorkspaceWrite {
                created =
                    created.add_rules(path_beneath_rules(roots, AccessFs::from_all(TARGET_ABI)))?;
            }
        }
        Ok(created.restrict_self()?.ruleset)
    }

    /// If this process was started as the helper, restrict it and `exec`
    /// the command; never returns then. Otherwise returns at once.
    pub fn run_if_requested() {
        let args: Vec<OsString> = std::env::args_os().collect();
        if args.get(1).is_none_or(|flag| flag != HELPER_FLAG) {
            return;
        }
        let text: Vec<String> = args
            .iter()
            .skip(2)
            .filter_map(|arg| arg.to_str().map(str::to_owned))
            .collect();
        let fail = |message: &str| -> ! {
            eprintln!("elitea sandbox: {message}");
            std::process::exit(EXIT_UNAVAILABLE);
        };
        let Some(separator) = text.iter().position(|arg| arg == "--") else {
            fail("malformed helper arguments");
        };
        let (head, command) = (&text[..separator], &text[separator + 1..]);
        let mode = match head.first().map(String::as_str) {
            Some("read-only") => SandboxMode::ReadOnly,
            Some("workspace-write") => SandboxMode::WorkspaceWrite,
            Some("full-access") => SandboxMode::FullAccess,
            _ => fail("unknown sandbox mode"),
        };
        let network = head.get(1).is_some_and(|value| value == "net");
        let roots: Vec<PathBuf> = head.iter().skip(2).map(PathBuf::from).collect();
        match restrict(mode, network, &roots) {
            Ok(RulesetStatus::NotEnforced) => fail("Landlock is not available on this kernel"),
            Ok(_) => {}
            Err(_) => fail(
                "the Landlock ruleset could not be applied (the kernel needs Landlock ABI 3, or 4 without network)",
            ),
        }
        let Some((program, rest)) = command.split_first() else {
            fail("no command");
        };
        let error = std::process::Command::new(program).args(rest).exec();
        eprintln!("elitea sandbox: cannot run the command: {}", error.kind());
        std::process::exit(127);
    }
}

#[cfg(all(test, unix))]
mod tests {
    use std::path::{Path, PathBuf};

    use super::{
        BWRAP_TRUNCATED_GAPS, Enforcement, LANDLOCK_GAPS, Prepared, SandboxConfig, SandboxRequest,
        bubblewrap, credential_paths, loopback_scoped, prepare, seatbelt,
    };
    use crate::error::ErrorCode;
    use crate::policy::SandboxMode;

    fn request(mode: SandboxMode, network: bool) -> SandboxRequest {
        SandboxRequest {
            writable_roots: vec![PathBuf::from("/work/space"), PathBuf::from("/tmp/session")],
            protected: vec![PathBuf::from("/work/space/vendor")],
            ..SandboxRequest::new(mode, network)
        }
    }

    /// A rule's hosts (#3005): one loopback port, the proxy's, and nothing
    /// else: no general outbound rule, no DNS, no listening; the port is a
    /// parameter, never profile text.
    #[test]
    fn a_scoped_network_reaches_the_proxy_port_only() {
        let scoped = SandboxRequest {
            network_proxy: Some(49_152),
            ..request(SandboxMode::WorkspaceWrite, false)
        };
        let (text, params) = seatbelt::profile(&scoped);
        assert!(text.contains("(allow network-outbound (remote ip (param \"NETWORK_PROXY\")))"));
        assert!(!text.contains("(allow network-outbound)\n"), "{text}");
        assert!(!text.contains("mDNSResponder"), "no DNS");
        assert!(!text.contains("network-bind"), "no listening");
        assert!(!text.contains("49152"), "the port travels as a parameter");
        assert!(params.contains(&("NETWORK_PROXY".to_owned(), "localhost:49152".to_owned())));
        // Never with the network on, and only where the list is enforced.
        let both = SandboxRequest {
            network: true,
            ..scoped.clone()
        };
        let refused = prepare(
            &both,
            &["/usr/bin/true".to_owned()],
            &SandboxConfig::default(),
        )
        .expect_err("never with the whole network");
        assert_eq!(refused.code(), ErrorCode::SandboxUnavailable);
        let container = SandboxConfig {
            container: true,
            ..SandboxConfig::default()
        };
        assert!(prepare(&scoped, &["/usr/bin/true".to_owned()], &container).is_err());
        let unenforced = SandboxConfig {
            allow_unenforced: true,
            ..SandboxConfig::default()
        };
        let prepared = prepare(&scoped, &["/usr/bin/true".to_owned()], &unenforced);
        if super::scoped_network_supported() {
            assert_eq!(prepared.expect("seatbelt").enforcement, Enforcement::Full);
        } else {
            assert!(
                prepared.is_err(),
                "refused even when unenforced commands run"
            );
        }
        let bwrap = bubblewrap::args(&scoped, &bubblewrap::Masks::default(), &["true".to_owned()]);
        assert!(bwrap.contains(&"--unshare-net".to_owned()));
    }

    /// A task worktree in the host's denied data is readable again for host
    /// git (read-only: no write rule), in both sandboxes; nothing else
    /// under the denied directory is.
    #[test]
    fn readable_roots_are_opened_again_read_only() {
        let request = SandboxRequest {
            deny_paths: vec![PathBuf::from("/data")],
            readable_roots: vec![PathBuf::from("/data/worktrees/a")],
            writable_roots: vec![PathBuf::from("/tmp/index")],
            ..SandboxRequest::new(SandboxMode::WorkspaceWrite, false)
        };
        let (text, params) = seatbelt::profile(&request);
        assert!(
            text.contains(
                "(allow file-read* file-read-data (subpath (param \"READABLE_ROOT_0\")))"
            )
        );
        assert!(!text.contains("(allow file-write* (subpath (param \"READABLE_ROOT_0\")))"));
        assert!(params.contains(&("READABLE_ROOT_0".to_owned(), "/data/worktrees/a".to_owned())));
        let masks = bubblewrap::Masks {
            hide_dirs: vec![PathBuf::from("/data")],
            ..bubblewrap::Masks::default()
        };
        let args = bubblewrap::args(&request, &masks, &[]);
        let tmpfs = args
            .windows(2)
            .position(|pair| pair == ["--tmpfs", "/data"])
            .expect("hidden");
        let rebound = args
            .windows(3)
            .position(|triple| triple == ["--ro-bind", "/data/worktrees/a", "/data/worktrees/a"])
            .expect("bound again");
        assert!(rebound > tmpfs, "bound over the mask");
    }

    /// What is denied inside a root opened again (`DenyList::reopening`: a
    /// deny-list file in a task worktree, its `path_deny` matches) stays
    /// denied: both sandboxes deny or mask it again AFTER the opening, as
    /// the later rule (SBPL) or mount (bwrap) wins.
    #[test]
    fn denials_inside_an_opened_root_come_after_the_opening() {
        let request = SandboxRequest {
            deny_paths: vec![
                PathBuf::from("/data"),
                PathBuf::from("/data/worktrees/a/secret.txt"),
                PathBuf::from("/data/worktrees/b/secret.txt"),
            ],
            readable_roots: vec![PathBuf::from("/data/worktrees/a")],
            writable_roots: vec![PathBuf::from("/data/worktrees/w")],
            deny_globs: vec![".env".to_owned()],
            deny_root: Some(PathBuf::from("/data/worktrees/w")),
            ..SandboxRequest::new(SandboxMode::WorkspaceWrite, false)
        };
        let (text, _) = seatbelt::profile(&request);
        let opened = text
            .find("(subpath (param \"READABLE_ROOT_0\")))")
            .expect("readable root opened");
        let reopened = text
            .find("(allow file-write* (subpath (param \"WRITABLE_ROOT_0\")))")
            .expect("writable root opened");
        let again = text
            .rfind("(deny file-read-data file-write*")
            .expect("denied again");
        assert!(again > opened && again > reopened, "{text}");
        let tail = &text[again..];
        let tail = &tail[..tail.find("\n\n").expect("closed")];
        assert!(tail.contains("(subpath (param \"DENY_1\"))"), "{tail}");
        assert!(tail.contains("(regex (param \"DENY_GLOB_0\"))"), "{tail}");
        // Not what holds an opened root, nor what lies outside every one.
        assert!(!tail.contains("\"DENY_0\""), "{tail}");
        assert!(!tail.contains("\"DENY_2\""), "{tail}");

        let masks = bubblewrap::Masks {
            hide_dirs: vec![PathBuf::from("/data")],
            hide_files: vec![
                PathBuf::from("/data/worktrees/a/secret.txt"),
                PathBuf::from("/data/worktrees/w/.env"),
            ],
            ..bubblewrap::Masks::default()
        };
        let args = bubblewrap::args(&request, &masks, &[]);
        let last = |window: &[&str]| {
            args.windows(window.len())
                .rposition(|found| found == window)
                .unwrap_or_else(|| panic!("{window:?} in {args:?}"))
        };
        let readable = last(&["--ro-bind", "/data/worktrees/a", "/data/worktrees/a"]);
        let writable = last(&["--bind", "/data/worktrees/w", "/data/worktrees/w"]);
        assert!(last(&["--ro-bind", "/dev/null", "/data/worktrees/a/secret.txt"]) > readable);
        assert!(last(&["--ro-bind", "/dev/null", "/data/worktrees/w/.env"]) > writable);
        assert!(
            last(&["--tmpfs", "/data"]) < readable,
            "the mask is not laid again"
        );
    }

    #[test]
    fn profiles_parameterise_paths_and_switch_network() {
        let (text, params) = seatbelt::profile(&request(SandboxMode::WorkspaceWrite, false));
        assert!(text.starts_with("(version 1)\n(deny default)"));
        assert!(
            !text.contains("/work/space"),
            "paths are parameters, not profile text"
        );
        assert!(text.contains("(require-all (subpath (param \"WRITABLE_ROOT_0\")) (require-not (subpath (param \"WRITABLE_ROOT_0_PROTECTED_0\"))))"));
        assert!(text.contains("(subpath (param \"WRITABLE_ROOT_1\"))"));
        assert!(!text.contains("(allow network"));
        assert!(params.contains(&("WRITABLE_ROOT_0".to_owned(), "/work/space".to_owned())));
        assert!(params.contains(&(
            "WRITABLE_ROOT_0_PROTECTED_0".to_owned(),
            "/work/space/vendor".to_owned()
        )));

        let (read_only, _) = seatbelt::profile(&request(SandboxMode::ReadOnly, true));
        assert!(!read_only.contains("(allow file-write*"));
        assert!(read_only.contains("(allow network-outbound)"));

        let (full, _) = seatbelt::profile(&request(SandboxMode::FullAccess, false));
        assert!(full.contains("(allow file-write*)\n"));
        assert!(!full.contains("(allow network"));
    }

    #[test]
    fn git_entries_are_read_only_at_any_depth_and_case() {
        let mut req = request(SandboxMode::WorkspaceWrite, false);
        req.git_roots = vec![PathBuf::from("/work/space")];
        let (text, params) = seatbelt::profile(&req);
        let deny = text.find("(deny file-write*").expect("a .git denial");
        let allow = text
            .find("(allow file-write*")
            .expect("the workspace allowance");
        assert!(deny > allow, "the denial comes last, so it wins");
        assert!(params.contains(&(
            "GIT_ROOT_0".to_owned(),
            "^/work/space/(.*/)?[.][gG][iI][tT](/|$)".to_owned()
        )));
        let full = SandboxRequest {
            mode: SandboxMode::FullAccess,
            ..req.clone()
        };
        assert!(seatbelt::profile(&full).0.contains("GIT_ROOT_0"));
    }

    /// The library names no app: a host's own directories come from the
    /// host ([`crate::deny::app_paths`] and the directories it resolved).
    #[test]
    fn credential_paths_name_no_host_app() {
        let home = Path::new("/nonexistent-home/me");
        assert!(
            credential_paths(home)
                .iter()
                .all(|path| !path.to_string_lossy().contains("ai.elitea")),
            "no bundle identifier in the shared list"
        );
    }

    /// A bubblewrap walk cut at its cap is partial: `path_deny` matches
    /// past it are not masked, so the command does not count as hiding what
    /// it denies (the session asks for it), and the result says why.
    #[test]
    fn a_truncated_bubblewrap_walk_does_not_hide_denied_paths() {
        let dir = tempfile::tempdir().expect("dir");
        let ws = crate::sys::canonicalize(dir.path()).expect("canonical");
        for index in 0..8 {
            std::fs::create_dir_all(ws.join(format!("d{index}/e"))).expect("dirs");
        }
        let request = SandboxRequest {
            writable_roots: vec![ws.clone()],
            git_roots: vec![ws.clone()],
            deny_root: Some(ws.clone()),
            ..SandboxRequest::new(SandboxMode::ReadOnly, false)
        };
        let config = SandboxConfig::default();
        let argv = ["true".to_owned()];
        let complete = super::bubblewrap::Masks::discover(&request);
        let full = super::bubblewrap::prepared("/b".into(), &request, &complete, &config, &argv)
            .expect("full");
        assert_eq!(full.enforcement, Enforcement::Full);
        assert!(full.hides_denied);
        assert_eq!(full.note, None);
        let capped = super::bubblewrap::Masks::discover_with_limit(&request, 3);
        let partial = super::bubblewrap::prepared("/b".into(), &request, &capped, &config, &argv)
            .expect("partial");
        assert_eq!(partial.enforcement, Enforcement::Partial);
        assert!(!partial.hides_denied, "asked, not run as confined");
        assert_eq!(partial.note, Some(super::BWRAP_TRUNCATED_GAPS));
    }

    /// A host-given `bwrap` is probed like the well-known ones: one that
    /// cannot run a confined command is not used.
    #[test]
    fn an_explicit_bubblewrap_path_is_probed() {
        let config = |path: &str| SandboxConfig {
            bubblewrap: Some(PathBuf::from(path)),
            ..SandboxConfig::default()
        };
        assert_eq!(
            super::bubblewrap::usable(&config("/nonexistent/bwrap")),
            None
        );
        assert_eq!(super::bubblewrap::usable(&config("/usr/bin/false")), None);
        assert_eq!(
            super::bubblewrap::usable(&config("/usr/bin/true")),
            Some(PathBuf::from("/usr/bin/true")),
            "a stand-in that succeeds passes the probe"
        );
    }

    /// #1223: loopback opens the loopback addresses only, never another
    /// address; off, the profile has no network rule at all.
    #[test]
    fn loopback_allows_localhost_only_and_is_off_by_default() {
        let (closed, _) = seatbelt::profile(&request(SandboxMode::WorkspaceWrite, false));
        assert!(!closed.contains("(allow network"), "{closed}");
        let mut req = request(SandboxMode::WorkspaceWrite, false);
        req.loopback = true;
        let (text, _) = seatbelt::profile(&req);
        let rules: Vec<&str> = text
            .lines()
            .filter(|line| line.starts_with("(allow network"))
            .collect();
        assert_eq!(
            rules,
            [
                "(allow network-bind (local ip \"localhost:*\"))",
                "(allow network-inbound (local ip \"localhost:*\"))",
                "(allow network-outbound (remote ip \"localhost:*\"))",
            ]
        );
        // With the network on, listening stays denied but on loopback.
        let mut open = request(SandboxMode::WorkspaceWrite, true);
        open.loopback = true;
        let (text, _) = seatbelt::profile(&open);
        let bind = text.find("(deny network-bind)").expect("deny");
        let local = text
            .find("(allow network-bind (local ip \"localhost:*\"))")
            .expect("allow");
        assert!(local > bind, "the later rule wins");
        // bubblewrap keeps its own namespace either way.
        let masks = bubblewrap::Masks::default();
        assert!(bubblewrap::args(&req, &masks, &[]).contains(&"--unshare-net".to_owned()));
        let scoped = |enforcement, note| {
            loopback_scoped(&Prepared {
                program: PathBuf::from("/x"),
                args: Vec::new(),
                enforcement,
                note,
                hides_denied: false,
            })
        };
        assert!(scoped(Enforcement::Full, None));
        assert!(scoped(Enforcement::Partial, Some(BWRAP_TRUNCATED_GAPS)));
        assert!(!scoped(Enforcement::Partial, Some(LANDLOCK_GAPS)));
        assert!(!scoped(Enforcement::None, None));
    }

    #[test]
    fn credentials_path_deny_keychain_and_listening_are_denied_by_default() {
        let mut req = request(SandboxMode::WorkspaceWrite, true);
        req.deny_paths = vec![
            PathBuf::from("/home/me/.ssh"),
            PathBuf::from("/home/me/.config/elitea*"),
        ];
        req.deny_globs = vec![".env".to_owned(), "secrets/**".to_owned()];
        req.deny_root = Some(PathBuf::from("/work/space"));
        let (text, params) = seatbelt::profile(&req);
        assert!(text.contains("(deny file-read-data file-write*"));
        assert!(text.contains("(subpath (param \"DENY_0\"))"));
        assert!(params.contains(&(
            "DENY_1".to_owned(),
            "^/home/me/[.]config/elitea[^/]*(/|$)".to_owned()
        )));
        assert!(
            !text.contains("com.apple.SecurityServer"),
            "no keychain by default"
        );
        assert!(text.contains("(deny network-bind)"));
        let env = params
            .iter()
            .find(|(name, _)| name == "DENY_GLOB_0")
            .map(|(_, value)| value.clone())
            .expect("glob");
        assert!(env.starts_with("^/work/space/(.*/)?"), "{env}");
        assert!(env.ends_with("(/.*)?$"), "{env}");

        req.allow_keychain = true;
        req.allow_listen = true;
        let (allowed, _) = seatbelt::profile(&req);
        assert!(allowed.contains("com.apple.SecurityServer"));
        assert!(!allowed.contains("(deny network-bind)"));

        let home = credential_paths(Path::new("/nonexistent-home"));
        for wanted in [
            ".ssh",
            ".aws",
            ".kube",
            ".netrc",
            ".git-credentials",
            "Library/Keychains",
        ] {
            assert!(
                home.contains(&Path::new("/nonexistent-home").join(wanted)),
                "{wanted}"
            );
        }
    }

    /// The additional folders (read only): `path_deny` is denied under each,
    /// relative to it, in Seatbelt and bubblewrap; nothing there is writable.
    #[test]
    fn path_deny_applies_inside_the_additional_folders() {
        let dir = tempfile::tempdir().expect("dir");
        let base = crate::sys::canonicalize(dir.path()).expect("canonical");
        let (ws, added) = (base.join("ws"), base.join("added"));
        std::fs::create_dir_all(&ws).expect("ws");
        std::fs::create_dir_all(added.join("src")).expect("added");
        std::fs::write(added.join("src/.env"), "x").expect("env");
        std::fs::write(added.join("src/a.rs"), "x").expect("a");
        let request = SandboxRequest {
            writable_roots: vec![ws.clone()],
            git_roots: vec![ws.clone()],
            deny_globs: vec![".env".to_owned()],
            deny_root: Some(ws.clone()),
            deny_glob_roots: vec![added.clone()],
            ..SandboxRequest::new(SandboxMode::WorkspaceWrite, false)
        };
        let (text, params) = seatbelt::profile(&request);
        let regex =
            seatbelt::deny_glob_regex(&added, ".env", crate::workspace::CASE_INSENSITIVE_FS)
                .expect("glob");
        assert!(
            params
                .iter()
                .any(|(name, value)| name == "DENY_GLOB_ROOT_0_0" && *value == regex)
        );
        assert!(text.contains("(regex (param \"DENY_GLOB_ROOT_0_0\"))"));
        assert!(
            !params
                .iter()
                .any(|(_, value)| value == &added.display().to_string()),
            "the folder is not a writable root"
        );

        let masks = super::bubblewrap::Masks::discover(&request);
        assert_eq!(masks.hide_files, vec![added.join("src/.env")]);
        let args = super::bubblewrap::args(&request, &masks, &["cat".to_owned()]).join(" ");
        assert!(!args.contains(&format!("--bind {0} {0}", added.display())));

        // No globs: the folder is not walked at all.
        let unwalked = SandboxRequest {
            deny_globs: Vec::new(),
            ..request
        };
        let masks = super::bubblewrap::Masks::discover_with_limit(&unwalked, 1);
        assert!(!masks.truncated);
    }

    #[test]
    fn an_additional_folder_has_its_own_walk_budget() {
        let dir = tempfile::tempdir().expect("dir");
        let base = crate::sys::canonicalize(dir.path()).expect("canonical");
        let (ws, added) = (base.join("ws"), base.join("added"));
        std::fs::create_dir_all(ws.join("src")).expect("ws");
        std::fs::write(ws.join("src/.env"), "x").expect("env");
        for name in ["a", "b", "c", "d"] {
            std::fs::create_dir_all(added.join(name)).expect("added");
        }
        std::fs::write(added.join("a/.env"), "x").expect("env");
        let request = SandboxRequest {
            writable_roots: vec![ws.clone()],
            git_roots: vec![ws.clone()],
            deny_globs: vec!["**/.env".to_owned()],
            deny_root: Some(ws.clone()),
            deny_glob_roots: vec![added.clone()],
            ..SandboxRequest::new(SandboxMode::WorkspaceWrite, false)
        };
        // The workspace (2 directories) fits; the folder (5) does not.
        let masks = super::bubblewrap::Masks::discover_with_limit(&request, 3);
        assert!(
            !masks.truncated,
            "the folder does not stop the workspace's commands"
        );
        assert_eq!(masks.hide_files, vec![ws.join("src/.env")]);
        assert_eq!(masks.hidden_folders, vec![added.clone()]);
        assert!(masks.hide_dirs.contains(&added), "hidden whole");
        let config = SandboxConfig::default();
        assert_eq!(
            super::bubblewrap::enforcement(&request, &masks, &config).expect("full"),
            Enforcement::Full
        );
        // Within its own budget, it is walked for its matches.
        let masks = super::bubblewrap::Masks::discover_with_limit(&request, 5);
        assert_eq!(masks.hidden_folders, Vec::<std::path::PathBuf>::new());
        assert!(masks.hide_files.contains(&added.join("a/.env")));
        assert!(super::bubblewrap::folder_fits(&added));
    }

    #[test]
    fn globs_translate_to_anchored_regexes() {
        let root = Path::new("/w");
        let regex = |glob: &str, fold| seatbelt::deny_glob_regex(root, glob, fold).expect("glob");
        assert_eq!(regex("*.pem", false), "^/w/(.*/)?[^/]*[.]pem(/.*)?$");
        assert_eq!(regex("secrets/**", false), "^/w/secrets/.*(/.*)?$");
        assert_eq!(regex("a?{b,c}", false), "^/w/(.*/)?a[^/](b|c)(/.*)?$");
        assert_eq!(regex("ab", true), "^/w/(.*/)?[aA][bB](/.*)?$");
        assert!(
            regex("caf\u{e9}", false).contains("(\u{e9}|e\u{301})"),
            "both normal forms"
        );
        assert_eq!(seatbelt::escape("/a.b(c)^"), "/a[.]b[(]c[)]\\^");
        assert!(seatbelt::glob_body("[abc", false).is_none());
    }

    #[cfg(unix)]
    #[test]
    fn a_socket_directory_reached_through_a_symlink_is_masked_once() {
        let dir = tempfile::tempdir().expect("dir");
        let real = std::fs::canonicalize(dir.path()).expect("canonical");
        std::fs::create_dir_all(real.join("run/user")).expect("run/user");
        std::os::unix::fs::symlink(real.join("run"), real.join("var-run")).expect("symlink");
        let direct = real.join("run/user").display().to_string();
        let linked = real.join("var-run/user").display().to_string();
        let missing = real.join("nothing/user").display().to_string();
        let dirs = super::bubblewrap::socket_mask_dirs(&[&direct, &linked, &missing]);
        assert_eq!(dirs, vec![real.join("run/user")]);
    }

    #[cfg(unix)]
    #[test]
    fn a_socket_file_reached_through_a_symlinked_parent_is_masked_once() {
        let dir = tempfile::tempdir().expect("dir");
        let real = std::fs::canonicalize(dir.path()).expect("canonical");
        std::fs::create_dir_all(real.join("run")).expect("run");
        std::fs::write(real.join("run/docker.sock"), b"").expect("sock stand-in");
        std::os::unix::fs::symlink(real.join("run"), real.join("var-run")).expect("symlink");
        let direct = real.join("run/docker.sock").display().to_string();
        let linked = real.join("var-run/docker.sock").display().to_string();
        let missing = real.join("run/none.sock").display().to_string();
        let files = super::bubblewrap::socket_mask_files(&[&linked, &direct, &missing]);
        assert_eq!(files, vec![real.join("run/docker.sock")]);
    }

    /// H3: on Linux the protected paths reach the sandbox: bubblewrap keeps
    /// every `.git` read-only, hides credentials and `path_deny` files, and
    /// unshares the network.
    #[test]
    fn bubblewrap_keeps_git_read_only_and_hides_what_is_denied() {
        let dir = tempfile::tempdir().expect("dir");
        let base = crate::sys::canonicalize(dir.path()).expect("canonical");
        let ws = base.join("ws");
        let data = base.join("data");
        let temp = data.join("tmp/s1");
        std::fs::create_dir_all(ws.join(".git/hooks")).expect("git");
        std::fs::create_dir_all(ws.join("vendor/lib/.GIT")).expect("nested git");
        std::fs::create_dir_all(ws.join("src")).expect("src");
        std::fs::write(ws.join("src/.env"), "x").expect("env");
        std::fs::create_dir_all(&temp).expect("temp");
        let request = SandboxRequest {
            writable_roots: vec![ws.clone(), temp.clone()],
            git_roots: vec![ws.clone()],
            deny_paths: vec![data.clone(), base.join("missing")],
            deny_globs: vec![".env".to_owned()],
            deny_root: Some(ws.clone()),
            ..SandboxRequest::new(SandboxMode::WorkspaceWrite, false)
        };
        let masks = super::bubblewrap::Masks::discover(&request);
        assert_eq!(masks.git, vec![ws.join(".git"), ws.join("vendor/lib/.GIT")]);
        assert_eq!(masks.hide_files, vec![ws.join("src/.env")]);
        assert_eq!(masks.hide_dirs, vec![data.clone()]);
        let args = super::bubblewrap::args(&request, &masks, &["make".to_owned()]);
        let joined = args.join(" ");
        let text = |path: &Path| path.display().to_string();
        assert!(joined.starts_with("--die-with-parent --unshare-pid --unshare-net --ro-bind / /"));
        assert!(joined.contains(&format!("--ro-bind-try {0} {0}", text(&ws.join(".git")))));
        assert!(joined.contains(&format!(
            "--ro-bind-try {0} {0}",
            text(&ws.join("vendor/lib/.GIT"))
        )));
        assert!(joined.contains(&format!(
            "--ro-bind /dev/null {}",
            text(&ws.join("src/.env"))
        )));
        let hide = joined
            .find(&format!("--tmpfs {}", text(&data)))
            .expect("data hidden");
        let rebind = joined
            .rfind(&format!("--bind {0} {0}", text(&temp)))
            .expect("temp");
        assert!(
            rebind > hide,
            "the temporary directory is bound over the mask"
        );
        let git = joined
            .find(&format!("--ro-bind-try {0} {0}", text(&ws.join(".git"))))
            .expect("git");
        let ws_bind = joined
            .find(&format!("--bind {0} {0}", text(&ws)))
            .expect("ws");
        assert!(git > ws_bind, ".git is bound read-only after the workspace");
        assert!(joined.ends_with("-- make"));

        let networked = SandboxRequest {
            network: true,
            ..request.clone()
        };
        assert!(
            !super::bubblewrap::args(&networked, &masks, &[]).contains(&"--unshare-net".to_owned())
        );
        let read_only = SandboxRequest {
            mode: SandboxMode::ReadOnly,
            ..request
        };
        let read_only = super::bubblewrap::args(&read_only, &masks, &[]).join(" ");
        assert!(!read_only.contains(&format!("--bind {0} {0}", text(&ws))));
    }

    /// Protected paths that do not exist (a fresh repository has no
    /// `commondir`, `modules/` or `info/`) are bound with `--ro-bind-try`:
    /// a plain `--ro-bind` of a missing source stops bwrap from starting.
    #[test]
    fn bubblewrap_binds_missing_protected_paths_with_try() {
        let missing = PathBuf::from("/nonexistent/repo/.git/commondir");
        let request = SandboxRequest {
            writable_roots: vec![PathBuf::from("/nonexistent/repo/.git")],
            protected: vec![missing.clone()],
            ..SandboxRequest::new(SandboxMode::WorkspaceWrite, false)
        };
        let masks = super::bubblewrap::Masks::default();
        let args = super::bubblewrap::args(&request, &masks, &["git".to_owned()]);
        let text = missing.display().to_string();
        let at = args
            .iter()
            .position(|arg| *arg == text)
            .expect("the protected path is bound");
        assert_eq!(args[at - 1], "--ro-bind-try");
        assert_eq!(args[at + 1], text);
        assert!(
            !args
                .windows(2)
                .any(|pair| pair[0] == "--ro-bind" && pair[1] == text),
            "never a plain --ro-bind of a path that may be missing"
        );
    }

    /// A walk that stops at its cap is incomplete: a command that may
    /// write is refused unless the host allows partial enforcement, and
    /// reads report `partial`.
    #[test]
    fn a_walk_past_its_cap_fails_closed() {
        let dir = tempfile::tempdir().expect("dir");
        let ws = crate::sys::canonicalize(dir.path()).expect("canonical");
        for index in 0..8 {
            std::fs::create_dir_all(ws.join(format!("d{index}/e"))).expect("dirs");
        }
        let request = SandboxRequest {
            writable_roots: vec![ws.clone()],
            git_roots: vec![ws.clone()],
            deny_root: Some(ws.clone()),
            ..SandboxRequest::new(SandboxMode::WorkspaceWrite, false)
        };
        let complete = super::bubblewrap::Masks::discover(&request);
        assert!(!complete.truncated);
        let config = SandboxConfig::default();
        assert_eq!(
            super::bubblewrap::enforcement(&request, &complete, &config).expect("full"),
            Enforcement::Full
        );
        let capped = super::bubblewrap::Masks::discover_with_limit(&request, 3);
        assert!(capped.truncated, "the cap was hit");
        assert_eq!(
            super::bubblewrap::enforcement(&request, &capped, &config)
                .expect_err("refused")
                .code(),
            ErrorCode::SandboxUnavailable
        );
        let opted_in = SandboxConfig {
            allow_partial: true,
            ..SandboxConfig::default()
        };
        assert_eq!(
            super::bubblewrap::enforcement(&request, &capped, &opted_in).expect("partial"),
            Enforcement::Partial
        );
        let read_only = SandboxRequest {
            mode: SandboxMode::ReadOnly,
            ..request
        };
        assert_eq!(
            super::bubblewrap::enforcement(&read_only, &capped, &config).expect("partial"),
            Enforcement::Partial
        );
    }

    /// The walk is cached per session until a write invalidates it.
    #[test]
    fn mask_walks_are_cached_until_invalidated() {
        let dir = tempfile::tempdir().expect("dir");
        let ws = crate::sys::canonicalize(dir.path()).expect("canonical");
        std::fs::create_dir_all(ws.join("src")).expect("src");
        let request = SandboxRequest {
            git_roots: vec![ws.clone()],
            deny_globs: vec![".env".to_owned()],
            deny_root: Some(ws.clone()),
            ..SandboxRequest::new(SandboxMode::WorkspaceWrite, false)
        };
        let config = SandboxConfig::default();
        let shared = config.clone();
        assert_eq!(
            config.masks.discover(&request).hide_files,
            [] as [std::path::PathBuf; 0]
        );
        assert_eq!(
            shared.masks.discover(&request).hide_files,
            [] as [std::path::PathBuf; 0]
        );
        assert_eq!(config.masks.walks(), 1, "clones share one cache");
        std::fs::write(ws.join("src/.env"), "x").expect("env");
        config.masks.invalidate();
        assert_eq!(
            config.masks.discover(&request).hide_files,
            vec![ws.join("src/.env")]
        );
        assert_eq!(config.masks.walks(), 2);
        let other = SandboxRequest {
            deny_globs: Vec::new(),
            ..request
        };
        assert_eq!(
            config.masks.discover(&other).hide_files,
            [] as [std::path::PathBuf; 0]
        );
        assert_eq!(config.masks.walks(), 3, "a different request walks");
        // Other additional folders: another walk, not the cached masks.
        let cached = SandboxRequest {
            deny_globs: vec![".env".to_owned()],
            ..other
        };
        assert_eq!(config.masks.discover(&cached).hide_files.len(), 1);
        assert_eq!(config.masks.walks(), 4);
        let added = tempfile::tempdir().expect("added");
        std::fs::write(added.path().join(".env"), "x").expect("env");
        let folders = SandboxRequest {
            deny_glob_roots: vec![crate::sys::canonicalize(added.path()).expect("canonical")],
            ..cached
        };
        assert_eq!(config.masks.discover(&folders).hide_files.len(), 2);
        assert_eq!(config.masks.walks(), 5, "other folders walk");
    }

    /// ADR-0034: inside the workspace runner's container, every request runs
    /// unwrapped at the `container` level; a desktop config never does.
    #[test]
    fn a_container_host_runs_commands_unwrapped() {
        let config = SandboxConfig {
            container: true,
            ..SandboxConfig::default()
        };
        let argv = vec!["cargo".to_owned(), "test".to_owned()];
        for (mode, network) in [
            (SandboxMode::ReadOnly, false),
            (SandboxMode::WorkspaceWrite, false),
            (SandboxMode::WorkspaceWrite, true),
            (SandboxMode::FullAccess, false),
        ] {
            let prepared = prepare(&request(mode, network), &argv, &config).expect("container");
            assert_eq!(prepared.enforcement, Enforcement::Container);
            assert_eq!(prepared.program, PathBuf::from("cargo"));
            assert_eq!(prepared.args, vec!["test".to_owned()]);
            assert!(prepared.hides_denied);
        }
        assert!(!SandboxConfig::default().container);
        assert_eq!(Enforcement::Container.as_str(), "container");
    }

    /// The harvested env reaches workspace commands only, through env(1),
    /// and never prints its values.
    #[test]
    fn a_container_env_is_added_to_workspace_commands_only() {
        let config = SandboxConfig {
            container: true,
            container_env: super::ContainerEnv::new(vec![
                ("DATABASE_URL".to_owned(), "postgres://u:p@db/x".to_owned()),
                ("bad name".to_owned(), "dropped".to_owned()),
            ]),
            ..SandboxConfig::default()
        };
        let argv = vec!["make".to_owned(), "test".to_owned()];
        let mut workspace = request(SandboxMode::WorkspaceWrite, true);
        workspace.git_roots = vec![PathBuf::from("/workspace")];
        let prepared = prepare(&workspace, &argv, &config).expect("command");
        assert_eq!(prepared.program, PathBuf::from("/usr/bin/env"));
        assert_eq!(
            prepared.args,
            vec!["DATABASE_URL=postgres://u:p@db/x", "make", "test"]
        );
        // Host git builds its requests without git roots: no env.
        let host_git = request(SandboxMode::ReadOnly, false);
        let git = prepare(&host_git, &argv, &config).expect("git");
        assert_eq!(git.program, PathBuf::from("make"));
        assert_eq!(format!("{:?}", config.container_env), "[\"DATABASE_URL\"]");
    }

    /// With the workspace root trusted, the harvested env cannot add git
    /// config (it would replace the command's `safe.directory`); without
    /// it, the harvested env is passed whole.
    #[test]
    fn a_trusted_root_keeps_git_config_out_of_the_container_env() {
        let env = super::ContainerEnv::new(vec![
            ("GIT_CONFIG_KEY_0".to_owned(), "core.pager".to_owned()),
            ("GIT_CONFIG_PARAMETERS".to_owned(), "x".to_owned()),
            ("TOKEN".to_owned(), "t".to_owned()),
        ]);
        let mut config = SandboxConfig {
            container: true,
            container_env: env,
            ..SandboxConfig::default()
        };
        let argv = vec!["git".to_owned(), "status".to_owned()];
        let mut workspace = request(SandboxMode::WorkspaceWrite, false);
        workspace.git_roots = vec![PathBuf::from("/workspace")];
        let untrusted = prepare(&workspace, &argv, &config).expect("command");
        assert_eq!(untrusted.args.len(), 5);
        config.git_safe_directory = Some(PathBuf::from("/workspace"));
        let trusted = prepare(&workspace, &argv, &config).expect("command");
        assert_eq!(trusted.args, vec!["TOKEN=t", "git", "status"]);
        assert!(super::is_git_config_env("GIT_CONFIG_VALUE_12"));
        assert!(!super::is_git_config_env("GIT_CONFIG_GLOBAL"));
    }

    /// H3: Landlock alone is partial and is refused unless the host opts in.
    #[cfg(target_os = "linux")]
    #[test]
    fn landlock_alone_is_refused_unless_partial_is_allowed() {
        let config = SandboxConfig {
            linux_helper: Some(PathBuf::from("/proc/self/exe")),
            bubblewrap: None,
            ..SandboxConfig::default()
        };
        if super::bubblewrap::usable(&config).is_some() {
            return;
        }
        let req = request(SandboxMode::WorkspaceWrite, false);
        let argv = vec!["true".to_owned()];
        assert_eq!(
            prepare(&req, &argv, &config).expect_err("partial").code(),
            ErrorCode::SandboxUnavailable
        );
        let allowed = SandboxConfig {
            allow_partial: true,
            ..config
        };
        let prepared = prepare(&req, &argv, &allowed).expect("partial allowed");
        assert_eq!(prepared.enforcement, Enforcement::Partial);
        assert_eq!(
            prepared.note,
            Some(super::LANDLOCK_GAPS),
            "the result says what is not hidden"
        );
        assert!(!prepared.hides_denied, "asked, not run as confined");
    }

    #[test]
    fn unconfined_requests_run_as_they_are_and_say_so() {
        let argv = vec!["echo".to_owned(), "hi".to_owned()];
        let prepared = prepare(
            &request(SandboxMode::FullAccess, true),
            &argv,
            &SandboxConfig::default(),
        )
        .expect("prepare");
        assert_eq!(prepared.program, PathBuf::from("echo"));
        assert_eq!(
            prepared.enforcement,
            Enforcement::None,
            "full access with the network is no sandbox"
        );
    }

    #[test]
    fn confinement_that_cannot_be_enforced_is_refused_unless_allowed() {
        let argv = vec!["true".to_owned()];
        let req = request(SandboxMode::WorkspaceWrite, false);
        let refused = prepare(&req, &argv, &SandboxConfig::default());
        if cfg!(target_os = "linux") {
            if let Ok(prepared) = &refused {
                // bubblewrap is installed: it enforces.
                assert_eq!(prepared.enforcement, Enforcement::Full);
                return;
            }
            assert_eq!(
                refused.expect_err("no helper").code(),
                ErrorCode::SandboxUnavailable
            );
            let allowed = prepare(
                &req,
                &argv,
                &SandboxConfig {
                    allow_unenforced: true,
                    ..SandboxConfig::default()
                },
            )
            .expect("allowed");
            assert_eq!(allowed.enforcement, Enforcement::None);
        } else if cfg!(target_os = "macos") {
            let prepared = refused.expect("seatbelt");
            assert_eq!(prepared.program, PathBuf::from("/usr/bin/sandbox-exec"));
            assert_eq!(prepared.enforcement, Enforcement::Full);
            assert_eq!(
                &prepared.args[prepared.args.len() - 2..],
                ["--".to_owned(), "true".to_owned()]
            );
        }
    }
}
