//! Additional folders: directories outside the workspace that the person
//! let the agent read, never write.
//!
//! The host decides which folders they are (a grant the person makes
//! through a host-side folder picker and a confirmation, stored in host
//! data) and gives them to the session ([`crate::session::LocalSession::set_read_roots`]).
//! Nothing the model sends can add one. What each surface does:
//!
//! | Surface | In an additional folder | Elsewhere outside the workspace |
//! |---|---|---|
//! | `read_file`, `list_tree`, `search_files`, `find_files`, `read_document` | read through a confined [`Workspace`] rooted at the folder (the same `path_deny` globs, relative to the folder, the `.git` rules and the session's deny list); the result names the folder (`additional_folder`); the turn records an untrusted read | refused (`outside_workspace`), as before |
//! | `write_file`, `edit_file`, `apply_patch`, every other write | refused (`outside_workspace`): writes stay in the workspace | refused |
//! | `run_command`, `run_tests`, `process_write` | the sandbox is unchanged: reads were already open outside the workspace (the deny list and `path_deny` hidden), writes confined. A command that names a path in the folder runs as decided, and the turn records an untrusted read | a command that names such a path (an operand, an option's value, attached or after `=`, a `key=value` value, an input redirect; `~`, `$HOME` and `${HOME}` expanded; links resolved before `..`) is asked before it runs, once the host gave the session its folders ([`OUTSIDE_REASON`]); "always allow" is not offered; when it runs, the turn records an untrusted read |
//!
//! Each path has the rules of one root: a folder that holds the workspace,
//! or one inside or around another folder, is left out. A host that never
//! gives a session its folders (the cloud runner) asks no such question.
//!
//! The command scan reads what the model wrote, like the classifier: a
//! script, a variable other than `$HOME`, or a program that opens files on
//! its own reads outside without being named, and the sandbox does not stop
//! it. It is a question in front of the person, not a boundary.

use std::path::{Component, Path, PathBuf};

use crate::error::ToolResult;
use crate::workspace::{Intent, Workspace, WsPath};

/// The most additional folders one workspace has.
pub const MAX_READ_ROOTS: usize = 16;

/// Why a command that names a path outside the workspace and its additional
/// folders is asked.
pub const OUTSIDE_REASON: &str = "it names a path outside this folder and its additional \
     folders; add that folder in Thread settings to stop this question";

/// System directories a command may name without a question: programs,
/// libraries and devices, never a person's documents.
const SYSTEM_PREFIXES: &[&str] = &[
    "/dev",
    "/proc",
    "/usr",
    "/bin",
    "/sbin",
    "/lib",
    "/lib32",
    "/lib64",
    "/System",
    "/nix/store",
    "/opt/homebrew",
];

/// The additional folders of one session, each opened as a read-only
/// [`Workspace`] with the session's deny rules.
///
/// The default (and [`Self::ungated`]) has no folders and no question: a
/// host that never gives a session its folders (the cloud runner) keeps
/// commands as its rules decide them. [`Self::open`] turns the question on.
#[derive(Debug, Default)]
pub struct ReadRoots {
    folders: Vec<Workspace>,
    /// The session's own directories outside the workspace (its temporary
    /// directory, the build tools' cache): a command names them without a
    /// question.
    exempt: Vec<PathBuf>,
    /// Whether a command that names a path outside is asked (a host that
    /// supports additional folders).
    gated: bool,
}

impl ReadRoots {
    /// No folders and no question, with the session's own directories
    /// (`exempt`) kept for when the host turns the question on.
    #[must_use]
    pub const fn ungated(exempt: Vec<PathBuf>) -> Self {
        Self {
            folders: Vec::new(),
            exempt,
            gated: false,
        }
    }

    /// The session's own directories a command names without a question.
    #[must_use]
    pub fn exempt_dirs(&self) -> &[PathBuf] {
        &self.exempt
    }

    /// Whether a command that names a path outside is asked.
    #[must_use]
    pub const fn gated(&self) -> bool {
        self.gated
    }

    /// Open each of `paths` (canonical directories) like `workspace`: the
    /// same `path_deny` globs and deny list, relative to the folder. Left
    /// out: a folder that cannot be opened (gone, the filesystem root, not a
    /// directory); the workspace, a folder inside it or one that holds it
    /// (its files would have the folder's rules, not the workspace's); and
    /// a folder inside or around one opened before it, so that each path
    /// has the rules of one root only. Commands that name a path outside
    /// are asked from now on.
    #[must_use]
    pub fn open(paths: &[PathBuf], workspace: &Workspace, exempt: Vec<PathBuf>) -> Self {
        let home_root = without_data_volume(workspace.root());
        let mut folders: Vec<Workspace> = Vec::new();
        for path in paths {
            if folders.len() >= MAX_READ_ROOTS {
                break;
            }
            let Ok(opened) = Workspace::open(path, workspace.deny_patterns()) else {
                continue;
            };
            let root = without_data_volume(opened.root());
            if overlaps(&root, &home_root)
                || folders
                    .iter()
                    .any(|folder| overlaps(&root, &without_data_volume(folder.root())))
            {
                continue;
            }
            folders.push(match workspace.deny_list() {
                Some(list) => opened.with_deny_list(list.clone()),
                None => opened,
            });
        }
        Self {
            folders,
            exempt,
            gated: true,
        }
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.folders.is_empty()
    }

    /// The folders' canonical roots.
    #[must_use]
    pub fn roots(&self) -> Vec<PathBuf> {
        self.folders
            .iter()
            .map(|f| f.root().to_path_buf())
            .collect()
    }

    /// The folder that holds the absolute path `argument`, and the path in
    /// it, checked against its deny rules for a read. `None`: no folder holds
    /// it (or it is not absolute).
    #[must_use]
    pub fn resolve(&self, argument: &str) -> Option<ToolResult<(&Workspace, WsPath)>> {
        if !Path::new(argument).is_absolute() {
            return None;
        }
        self.folders
            .iter()
            .find_map(|folder| match folder.resolve(argument, Intent::Read) {
                Ok(path) => Some(Ok((folder, path))),
                Err(error) if error.code() == crate::error::ErrorCode::OutsideWorkspace => None,
                Err(error) => Some(Err(error)),
            })
    }

    /// The absolute path of `argument` when it is `~/…` and an additional
    /// folder holds what it names under the home folder (how the host's
    /// environment section names the folders: without the user's name).
    #[must_use]
    pub fn expand_home(&self, argument: &str) -> Option<String> {
        let rest = argument.strip_prefix("~/")?;
        let expanded = crate::sys::home_dir()?.join(rest).display().to_string();
        self.resolve(&expanded).is_some().then_some(expanded)
    }

    /// How the host names `root` to the model: `~/…` under `home`, else
    /// the path; `None` when a component is not a plain name (ASCII
    /// letters, digits, `.`, `_`, `-`, space; at most 64 bytes) or the path
    /// is not under `home` and holds the user's name some other way.
    #[must_use]
    pub fn shown(root: &Path, home: Option<&Path>) -> Option<String> {
        let (prefix, rest) = match home.and_then(|home| root.strip_prefix(home).ok()) {
            Some(rest) => ("~/", rest),
            None => ("/", root.strip_prefix("/").ok()?),
        };
        let mut parts = Vec::new();
        for component in rest.components() {
            let Component::Normal(name) = component else {
                return None;
            };
            let name = name.to_str()?;
            let plain = !name.is_empty()
                && name.len() <= 64
                && !name.starts_with('-')
                && name
                    .bytes()
                    .all(|byte| byte.is_ascii_alphanumeric() || b"._- ".contains(&byte));
            if !plain {
                return None;
            }
            parts.push(name);
        }
        // Outside the home folder, a path that names a home elsewhere
        // (`/Users/<name>`, `/home/<name>`) is withheld.
        if prefix == "/" && matches!(parts.first(), Some(&("Users" | "home"))) {
            return None;
        }
        (!parts.is_empty()).then(|| format!("{prefix}{}", parts.join("/")))
    }

    /// Whether a folder holds the canonical path `path`.
    #[must_use]
    pub fn holds(&self, path: &Path) -> bool {
        let path = without_data_volume(path);
        self.folders
            .iter()
            .any(|folder| path.starts_with(without_data_volume(folder.root())))
    }

    fn exempt(&self, path: &Path) -> bool {
        self.exempt.iter().any(|dir| path.starts_with(dir))
            || (!path.starts_with("/System/Volumes")
                && SYSTEM_PREFIXES
                    .iter()
                    .any(|prefix| path.starts_with(prefix)))
    }

    /// What `command` (run in `cwd`, in the workspace at `root`) names
    /// outside the workspace: each word ([`words::words`]) and each value
    /// it carries ([`operands`]), resolved as the kernel would
    /// ([`physical`]). Nothing while the question is off.
    #[must_use]
    pub fn scan(&self, command: &str, root: &Path, cwd: &Path) -> OutsideScan {
        let mut scan = OutsideScan::default();
        if !self.gated {
            return scan;
        }
        let home = crate::sys::home_dir();
        let root = without_data_volume(root);
        for word in words::words(command) {
            for operand in operands(&word) {
                let path = match candidate(operand, cwd, home.as_deref()) {
                    Named::Nothing => continue,
                    Named::Unresolved => {
                        scan.ungranted.get_or_insert_with(|| word.clone());
                        continue;
                    }
                    Named::Path(path) => path,
                };
                if path.starts_with(&root) || self.exempt(&path) {
                    continue;
                }
                if self.holds(&path) {
                    scan.granted = true;
                } else if scan.ungranted.is_none() {
                    scan.ungranted = Some(word.clone());
                }
            }
        }
        scan
    }
}

/// Whether `a` and `b` are one directory or one holds the other.
fn overlaps(a: &Path, b: &Path) -> bool {
    a.starts_with(b) || b.starts_with(a)
}

/// `path` without macOS's `/System/Volumes/Data` prefix: the data volume's
/// firmlinked path (`/System/Volumes/Data/Users/x` is `/Users/x`), so that
/// one directory has one spelling when paths are compared. Elsewhere,
/// `path`.
#[must_use]
pub fn without_data_volume(path: &Path) -> PathBuf {
    #[cfg(target_os = "macos")]
    if let Ok(rest) = path.strip_prefix("/System/Volumes/Data")
        && rest.parent().is_some()
    {
        return Path::new("/").join(rest);
    }
    path.to_path_buf()
}

/// What a command names outside its workspace.
#[derive(Clone, Debug, Default, Eq, PartialEq)]
pub struct OutsideScan {
    /// The first word naming a path in no additional folder.
    pub ungranted: Option<String>,
    /// Whether it names a path in an additional folder.
    pub granted: bool,
}

impl OutsideScan {
    /// Whether it names anything outside the workspace.
    #[must_use]
    pub const fn reads_outside(&self) -> bool {
        self.granted || self.ungranted.is_some()
    }
}

/// The strings in `word` that may name a path: the word; the value of
/// `--option=value`; the value attached to a short option (`-f/x`,
/// `-C/x`, `-xf/x`); the value of `key=value` (`dd if=/x`, `FOO=/x`).
fn operands(word: &str) -> Vec<&str> {
    let mut out = Vec::new();
    if let Some(long) = word.strip_prefix("--") {
        out.extend(long.split_once('=').map(|(_, value)| value));
        return out;
    }
    let word = match word.strip_prefix('-') {
        Some(short) => {
            let mut letters = short.chars();
            letters.next();
            let attached = letters.as_str();
            // `-xf/x`: from where a path starts, after more letters.
            if let Some(at) = attached.find(['/', '~', '$', '.'])
                && at > 0
            {
                out.push(&attached[at..]);
            }
            attached
        }
        None => word,
    };
    if word.is_empty() {
        return out;
    }
    out.push(word);
    if let Some((key, value)) = word.split_once('=')
        && !key.is_empty()
    {
        out.push(value);
    }
    out
}

/// What a command word names.
enum Named {
    /// Not a path: a URL, a word no file answers to.
    Nothing,
    /// A path only the shell can resolve (`~other`).
    Unresolved,
    /// This canonical path.
    Path(PathBuf),
}

/// What `word` names, as a canonical path when it can be resolved.
fn candidate(word: &str, cwd: &Path, home: Option<&Path>) -> Named {
    if word.is_empty() || word.contains("://") {
        return Named::Nothing;
    }
    // A glob names the directory it lists.
    let word = match word.find(['*', '?', '[']) {
        Some(at) => word[..at].rsplit_once('/').map_or("", |(dir, _)| dir),
        None => word,
    };
    if word.is_empty() {
        return Named::Nothing;
    }
    let expanded = if let Some(rest) = home_relative(word) {
        match home {
            Some(home) => home.join(rest),
            None => return Named::Unresolved,
        }
    } else if word.starts_with('~') {
        return Named::Unresolved;
    } else if word.contains('$') || word.contains('`') {
        // A variable other than `$HOME`: unknown (see the module notes).
        return Named::Nothing;
    } else {
        cwd.join(word)
    };
    let explicit = Path::new(word).is_absolute()
        || home_relative(word).is_some()
        || Path::new(word)
            .components()
            .any(|c| matches!(c, Component::ParentDir));
    let resolved = physical(&expanded);
    if resolved.missing && (!explicit || resolved.existing == 0) {
        // A relative word no file answers to is not a path, nor is a path
        // nothing under the filesystem root answers to (`/api/v1`).
        return Named::Nothing;
    }
    Named::Path(without_data_volume(&resolved.path))
}

fn names(path: &Path) -> usize {
    path.components()
        .filter(|c| matches!(c, Component::Normal(_)))
        .count()
}

/// A path resolved as the kernel resolves it.
struct Physical {
    /// Each existing component resolved (links followed) before the next is
    /// applied; the missing rest as written, `.` and `..` removed.
    path: PathBuf,
    /// Whether a component does not exist.
    missing: bool,
    /// How many components below the filesystem root exist.
    existing: usize,
}

/// `path` resolved component by component: `docs/../x`, with `docs` a link
/// to `/elsewhere`, is `/x` beside `/elsewhere`, as the kernel opens it,
/// not the `x` beside `docs`.
fn physical(path: &Path) -> Physical {
    let mut out = Physical {
        path: PathBuf::new(),
        missing: false,
        existing: 0,
    };
    for component in path.components() {
        match component {
            Component::Prefix(_) | Component::RootDir => out.path.push(component),
            Component::CurDir => {}
            Component::ParentDir => {
                out.path.pop();
                if !out.missing {
                    out.existing = names(&out.path);
                }
            }
            Component::Normal(name) => {
                out.path.push(name);
                if out.missing {
                    continue;
                }
                match crate::sys::canonicalize(&out.path) {
                    Ok(canonical) => {
                        out.existing = names(&canonical);
                        out.path = canonical;
                    }
                    Err(_) => out.missing = true,
                }
            }
        }
    }
    out
}

fn home_relative(word: &str) -> Option<&str> {
    for prefix in ["~", "$HOME", "${HOME}"] {
        if let Some(rest) = word.strip_prefix(prefix)
            && (rest.is_empty() || rest.starts_with('/'))
        {
            return Some(rest.trim_start_matches('/'));
        }
    }
    None
}

mod words;

#[cfg(test)]
mod tests;
