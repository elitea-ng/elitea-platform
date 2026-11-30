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
//! | `run_command`, `run_tests`, `process_write` | the sandbox is unchanged: reads were already open outside the workspace (the deny list and `path_deny` hidden), writes confined. A command that names a path in the folder runs as decided, and the turn records an untrusted read | a command that names such a path (an operand, an option value, an input redirect) is asked before it runs ([`OUTSIDE_REASON`]); "always allow" is not offered; when it runs, the turn records an untrusted read |
//!
//! The command scan reads what the model wrote, like the classifier: a
//! script, a variable other than `$HOME`, or a program that opens files on
//! its own reads outside without being named, and the sandbox does not stop
//! it. It is a question in front of the person, not a boundary.

use std::path::{Component, Path, PathBuf};

use crate::command::analyse;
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
#[derive(Debug, Default)]
pub struct ReadRoots {
    folders: Vec<Workspace>,
    /// The session's own directories outside the workspace (its temporary
    /// directory, the build tools' cache): a command names them without a
    /// question.
    exempt: Vec<PathBuf>,
}

impl ReadRoots {
    /// Open each of `paths` (canonical directories) like `workspace`: the
    /// same `path_deny` globs and deny list. A folder that cannot be opened
    /// (gone, the filesystem root, not a directory) is left out.
    #[must_use]
    pub fn open(paths: &[PathBuf], workspace: &Workspace, exempt: Vec<PathBuf>) -> Self {
        let folders = paths
            .iter()
            .take(MAX_READ_ROOTS)
            .filter_map(|path| {
                let opened = Workspace::open(path, workspace.deny_patterns()).ok()?;
                // Never the workspace itself, nor a folder inside it.
                if opened.root().starts_with(workspace.root()) {
                    return None;
                }
                Some(match workspace.deny_list() {
                    Some(list) => opened.with_deny_list(list.clone()),
                    None => opened,
                })
            })
            .collect();
        Self { folders, exempt }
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
        self.folders
            .iter()
            .any(|folder| path.starts_with(folder.root()))
    }

    fn exempt(&self, path: &Path) -> bool {
        self.exempt.iter().any(|dir| path.starts_with(dir))
            || SYSTEM_PREFIXES
                .iter()
                .any(|prefix| path.starts_with(prefix))
    }

    /// What `command` (run in `cwd`, in the workspace at `root`) names
    /// outside the workspace.
    #[must_use]
    pub fn scan(&self, command: &str, root: &Path, cwd: &Path) -> OutsideScan {
        let mut scan = OutsideScan::default();
        let home = crate::sys::home_dir();
        let mut words: Vec<String> = analyse(command)
            .segments()
            .into_iter()
            .flat_map(|argv| argv.into_iter().skip(1))
            .collect();
        words.extend(input_redirects(command));
        for word in words {
            let path = match candidate(&word, cwd, home.as_deref()) {
                Named::Nothing => continue,
                Named::Unresolved => {
                    scan.ungranted.get_or_insert(word);
                    continue;
                }
                Named::Path(path) => path,
            };
            if path.starts_with(root) || self.exempt(&path) {
                continue;
            }
            if self.holds(&path) {
                scan.granted = true;
            } else if scan.ungranted.is_none() {
                scan.ungranted = Some(word);
            }
        }
        scan
    }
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

/// The targets of `<` input redirections (not here-documents or process
/// substitutions).
fn input_redirects(command: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut words = command.split_whitespace().peekable();
    while let Some(word) = words.next() {
        let Some(at) = word.find('<') else {
            continue;
        };
        let rest = &word[at + 1..];
        if rest.starts_with('<') || rest.starts_with('(') || word[..at].contains('<') {
            continue;
        }
        let target = if rest.is_empty() {
            words.next().map(str::to_owned)
        } else {
            Some(rest.to_owned())
        };
        if let Some(target) = target {
            out.push(target.trim_matches(['\'', '"']).to_owned());
        }
    }
    out
}

/// What a command word names.
enum Named {
    /// Not a path: a flag, a URL, a word no file answers to.
    Nothing,
    /// A path only the shell can resolve (`~other`).
    Unresolved,
    /// This canonical path.
    Path(PathBuf),
}

/// What `word` names, as a canonical path when it can be resolved.
fn candidate(word: &str, cwd: &Path, home: Option<&Path>) -> Named {
    // `--manifest-path=/x`: the value.
    let word = match word.split_once('=') {
        Some((flag, value)) if flag.starts_with("--") => value,
        _ if word.starts_with('-') => return Named::Nothing,
        _ => word,
    };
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
        || word.starts_with('~')
        || word.starts_with("$HOME")
        || word.starts_with("${HOME}")
        || Path::new(word)
            .components()
            .any(|c| matches!(c, Component::ParentDir));
    let normal = normalise(&expanded);
    if let Ok(canonical) = crate::sys::canonicalize(&normal) {
        return Named::Path(canonical);
    }
    if !explicit {
        // A relative word no file answers to is not a path.
        return Named::Nothing;
    }
    // The longest part that exists, resolved, with the rest as written.
    let mut existing = normal.as_path();
    let mut rest = Vec::new();
    while let Some(parent) = existing.parent() {
        if let Some(name) = existing.file_name() {
            rest.push(name.to_owned());
        }
        existing = parent;
        if parent.parent().is_some()
            && let Ok(canonical) = crate::sys::canonicalize(parent)
        {
            let mut out = canonical;
            out.extend(rest.iter().rev());
            return Named::Path(out);
        }
    }
    // Nothing under the filesystem root answers to it (`/api/v1`).
    Named::Nothing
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

/// `path` with `.` and `..` removed lexically.
fn normalise(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for component in path.components() {
        match component {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other),
        }
    }
    out
}

#[cfg(test)]
mod tests;
