//! The changed files of one GitLab merge request, shared by the `gitlab` and
//! `gitlab_org` families (#4542): the arguments that window a large merge
//! request, the choice of files, and the note that says what is missing.
//!
//! GitLab limits how many files and how much diff text one `changes` answer
//! holds and sets `overflow` to `true` when it left something out. The same
//! files are read page by page from `merge_requests/:iid/diffs` (GitLab docs,
//! "Merge requests API": `page`, `per_page`, and `collapsed` / `too_large` per
//! file since GitLab 18.4). The arguments are the ones of the Azure DevOps
//! `list_pull_request_files` (#4536).

use serde_json::{Map, Value, json};

/// Files one call reads from the server: ten pages of 100.
pub(in crate::toolkits) const MAX_FILES_READ: usize = 1_000;
/// Files one call returns with their diffs.
const MAX_DIFF_FILES: usize = 100;
/// Files one call lists without diffs when `max_files` is not given.
const DEFAULT_PATH_FILES: usize = 1_000;
/// Bytes of rendered files one answer holds, below the output cap.
pub(in crate::toolkits) const LISTING_BUDGET_BYTES: usize = 400_000;
const MAX_FILTER_ITEMS: usize = 32;
const MAX_FILTER_BYTES: usize = 1_024;
const MAX_NAMED_FILES: usize = 5;

pub(in crate::toolkits) const OPTION_KEYS: [&str; 5] = [
    "paths_only",
    "max_files",
    "offset",
    "name_filter",
    "change_types",
];

/// The arguments of `get_pr_changes` beyond the merge request number.
#[derive(Clone, Debug, Default)]
pub(in crate::toolkits) struct ChangeOptions {
    /// Whether the call named any option; none keeps the answer of old.
    pub(in crate::toolkits) explicit: bool,
    pub(in crate::toolkits) paths_only: bool,
    pub(in crate::toolkits) max_files: Option<usize>,
    pub(in crate::toolkits) offset: usize,
    pub(in crate::toolkits) name_filter: Option<String>,
    pub(in crate::toolkits) change_types: Vec<String>,
}

/// The options of a call; `None` when an argument is malformed. A `null` is
/// an absent argument.
pub(in crate::toolkits) fn parse_options(arguments: &Map<String, Value>) -> Option<ChangeOptions> {
    let present: Vec<(&str, &Value)> = arguments
        .iter()
        .filter(|(key, value)| OPTION_KEYS.contains(&key.as_str()) && !value.is_null())
        .map(|(key, value)| (key.as_str(), value))
        .collect();
    let find = |name: &str| {
        present
            .iter()
            .find(|(key, _)| *key == name)
            .map(|(_, v)| *v)
    };
    let count = |name: &str, least: u64| -> Option<Option<usize>> {
        match find(name) {
            None => Some(None),
            Some(value) => {
                let value = value.as_u64().filter(|value| *value >= least)?;
                Some(Some(usize::try_from(value).ok()?))
            }
        }
    };
    let paths_only = match find("paths_only") {
        None => false,
        Some(value) => value.as_bool()?,
    };
    let name_filter = match find("name_filter") {
        None => None,
        Some(value) => {
            let text = value
                .as_str()
                .filter(|text| text.len() <= MAX_FILTER_BYTES)?;
            Some(text.trim().to_owned()).filter(|text| !text.is_empty())
        }
    };
    let change_types = match find("change_types") {
        None => Vec::new(),
        Some(value) => {
            let items = value
                .as_array()
                .filter(|items| items.len() <= MAX_FILTER_ITEMS)?;
            let mut types = Vec::new();
            for item in items {
                let text = item
                    .as_str()
                    .filter(|text| text.len() <= MAX_FILTER_BYTES)?;
                let text = text.trim();
                if !text.is_empty() {
                    types.push(text.to_owned());
                }
            }
            types
        }
    };
    Some(ChangeOptions {
        explicit: !present.is_empty(),
        paths_only,
        max_files: count("max_files", 1)?,
        offset: count("offset", 0)?.unwrap_or(0),
        name_filter,
        change_types,
    })
}

/// The schema of the options, for the tool's argument object.
pub(in crate::toolkits) fn option_properties() -> Vec<(&'static str, Value)> {
    vec![
        (
            "paths_only",
            json!({"type":["boolean","null"],"default":false,
                "description":"If true, list only each file's path and change type and no diffs. Use it first on a large merge request."}),
        ),
        (
            "max_files",
            json!({"type":["integer","null"],"minimum":1,"default":null,
                "description":"Maximum number of files to return. Default 100 with diffs (also the most), 1000 with paths_only (also the most)."}),
        ),
        (
            "offset",
            json!({"type":["integer","null"],"minimum":0,"default":null,
                "description":"Number of matching files to skip (0-indexed). The note in the answer says what to pass to read the next part."}),
        ),
        (
            "name_filter",
            json!({"type":["string","null"],"default":null,
                "description":"Return only files whose path contains this text, ignoring case, e.g. `src/api/` or `.test.ts`."}),
        ),
        (
            "change_types",
            json!({"type":["array","null"],"items":{"type":"string"},"default":null,
                "description":"Return only files with one of these change types: add, edit, delete, rename, e.g. ['add', 'edit']."}),
        ),
    ]
}

/// What the server listed for one merge request.
pub(in crate::toolkits) struct ChangeSet {
    pub(in crate::toolkits) files: Vec<Value>,
    /// `overflow` of the `changes` answer: GitLab left files or diff text out.
    pub(in crate::toolkits) overflow: bool,
    /// More files exist than this tool reads: `files.len()` is a floor.
    pub(in crate::toolkits) cut: bool,
    /// The page-by-page read failed, so `files` is the first answer only.
    pub(in crate::toolkits) paging_failed: bool,
}

impl ChangeSet {
    /// The set of a `changes` answer, or `None` for a malformed one.
    pub(in crate::toolkits) fn from_changes(response: &Value) -> Option<Self> {
        let files = response.get("changes").and_then(Value::as_array)?.clone();
        let overflow = response
            .get("overflow")
            .and_then(Value::as_bool)
            .unwrap_or(false);
        Some(Self {
            files,
            overflow,
            cut: false,
            paging_failed: false,
        })
    }
}

fn flag(file: &Value, name: &str) -> bool {
    file.get(name).and_then(Value::as_bool).unwrap_or(false)
}

fn text<'a>(file: &'a Value, name: &str) -> &'a str {
    file.get(name).and_then(Value::as_str).unwrap_or("")
}

/// The change types of a file, in the vocabulary of the tool.
pub(in crate::toolkits) fn change_types_of(file: &Value) -> Vec<&'static str> {
    let mut types = Vec::new();
    if flag(file, "new_file") {
        types.push("add");
    }
    if flag(file, "deleted_file") {
        types.push("delete");
    }
    if flag(file, "renamed_file") {
        types.push("rename");
    }
    let content_changed = !text(file, "diff").is_empty() || flag(file, "too_large");
    if !flag(file, "new_file")
        && !flag(file, "deleted_file")
        && (!flag(file, "renamed_file") || content_changed)
    {
        types.push("edit");
    }
    types
}

/// The path an agent names a file by: the new one, the old one for a delete.
pub(in crate::toolkits) fn display_path(file: &Value) -> &str {
    let new_path = text(file, "new_path");
    if new_path.is_empty() || flag(file, "deleted_file") {
        text(file, "old_path")
    } else {
        new_path
    }
}

/// One line of a `paths_only` answer.
pub(in crate::toolkits) fn path_line(file: &Value) -> String {
    let mut line = format!(
        "{} ({})",
        display_path(file),
        change_types_of(file).join(", ")
    );
    if flag(file, "renamed_file") && text(file, "old_path") != text(file, "new_path") {
        line.push_str(" from ");
        line.push_str(text(file, "old_path"));
    }
    line
}

/// A file whose diff text GitLab did not send.
fn diff_left_out(file: &Value) -> bool {
    flag(file, "too_large") || flag(file, "collapsed")
}

/// The files of one call: the matching ones and the window read from them.
pub(in crate::toolkits) struct Selection<'a> {
    pub(in crate::toolkits) matching: Vec<&'a Value>,
    pub(in crate::toolkits) start: usize,
    pub(in crate::toolkits) end: usize,
    /// `max_files` was asked above the limit and lowered.
    pub(in crate::toolkits) clamped_to: Option<usize>,
}

pub(in crate::toolkits) fn select<'a>(
    set: &'a ChangeSet,
    options: &ChangeOptions,
) -> Selection<'a> {
    let needle = options.name_filter.as_deref().map(str::to_lowercase);
    let wanted_types: Vec<String> = options
        .change_types
        .iter()
        .map(|value| value.to_lowercase())
        .collect();
    let matching: Vec<&Value> = set
        .files
        .iter()
        .filter(|file| {
            let name_ok = needle.as_deref().is_none_or(|needle| {
                text(file, "new_path").to_lowercase().contains(needle)
                    || text(file, "old_path").to_lowercase().contains(needle)
            });
            let type_ok = wanted_types.is_empty()
                || change_types_of(file)
                    .iter()
                    .any(|kind| wanted_types.iter().any(|wanted| wanted == kind));
            name_ok && type_ok
        })
        .collect();
    let (default, ceiling) = if options.paths_only {
        (DEFAULT_PATH_FILES, MAX_FILES_READ)
    } else {
        (MAX_DIFF_FILES, MAX_DIFF_FILES)
    };
    let wanted = options.max_files.unwrap_or(default);
    let limit = wanted.min(ceiling);
    let start = options.offset.min(matching.len());
    let end = start.saturating_add(limit).min(matching.len());
    Selection {
        matching,
        start,
        end,
        clamped_to: (wanted > ceiling).then_some(ceiling),
    }
}

/// The note that goes before the files, or `None` when the answer is the
/// whole merge request and nothing was left out. `shown` are the files
/// written, in order, starting at `selection.start`.
pub(in crate::toolkits) fn note(
    set: &ChangeSet,
    options: &ChangeOptions,
    selection: &Selection<'_>,
    shown: &[&Value],
) -> Option<String> {
    let matching = selection.matching.len();
    let end = selection.start + shown.len();
    let missing_diffs: Vec<&str> = if options.paths_only {
        Vec::new()
    } else {
        shown
            .iter()
            .filter(|file| diff_left_out(file))
            .map(|file| display_path(file))
            .collect()
    };
    let complete = selection.start == 0 && end == matching;
    if !options.explicit
        && complete
        && !set.overflow
        && !set.cut
        && !set.paging_failed
        && missing_diffs.is_empty()
    {
        return None;
    }
    let mut lines: Vec<String> = Vec::new();
    let at_least = if set.cut { "at least " } else { "" };
    lines.push(format!(
        "files: {at_least}{} changed, {matching} match; returned {} from offset {}",
        set.files.len(),
        shown.len(),
        selection.start
    ));
    if set.paging_failed {
        lines.push(format!(
            "INCOMPLETE: GitLab left files out of its answer (overflow) and the page-by-page list could not be read, so only the {} files of the first answer are known. Other files of this merge request are missing here.",
            set.files.len()
        ));
    } else if set.cut {
        lines.push(format!(
            "INCOMPLETE: this merge request has more than {MAX_FILES_READ} changed files. The tool reads at most {MAX_FILES_READ}, so the files after them cannot be read here."
        ));
    } else if set.overflow {
        lines.push(
            "GitLab left files or diff text out of its first answer (overflow), so the files were read page by page. GitLab's diff limits still apply to this merge request, so the diff text of some files may be shortened.".to_owned(),
        );
    }
    if let Some(limit) = selection.clamped_to {
        lines.push(format!(
            "max_files was lowered to {limit}, the most one call returns{}.",
            if options.paths_only {
                ""
            } else {
                " with diffs (paths_only has a higher limit)"
            }
        ));
    }
    if !missing_diffs.is_empty() {
        let named: Vec<&str> = missing_diffs
            .iter()
            .copied()
            .take(MAX_NAMED_FILES)
            .collect();
        let more = missing_diffs.len() - named.len();
        lines.push(format!(
            "INCOMPLETE: GitLab sent no diff text for {} of the files below because it is too large or collapsed: {}{}.",
            missing_diffs.len(),
            named.join(", "),
            if more > 0 {
                format!(" and {more} more")
            } else {
                String::new()
            }
        ));
    }
    if selection.start >= matching && matching > 0 {
        lines.push(format!(
            "offset {} is past the end: {matching} files match.",
            options.offset
        ));
    } else if end < selection.end {
        lines.push("The answer was cut at its size limit before max_files.".to_owned());
    }
    if end < matching {
        lines.push(format!(
            "Showing files {}-{end} of {matching}. Call again with offset={end} for the next part.",
            selection.start + 1
        ));
    }
    Some(format!("note: {}\n\n", lines.join("\nnote: ")))
}
