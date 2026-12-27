//! The allowed-targets list of a toolkit and the one resolver (ADR-0044
//! amendment 2, A2.2 rules 1 and 2).
//!
//! A toolkit of a family with targets (GitHub, Bitbucket, Azure DevOps, qTest)
//! may carry a list in its settings under [`SETTING_KEY`]: the repositories or
//! projects it may reach inside what its credential reaches. No list means no
//! restriction on top of the credential, exactly as before the list existed.
//!
//! Every call of such a toolkit resolves to one target, in one place:
//!
//! 1. the target the call names, else
//! 2. the toolkit's default target, else
//! 3. the refusal [`TARGET_REQUIRED`].
//!
//! A target the non-empty list does not allow is refused with
//! [`TARGET_NOT_ALLOWED`]. Both refusals name the default and the list, so the
//! agent can find a valid target. The resolver does not replace what a family
//! does with a target: it runs before the tool, through [`guard_toolset`], and
//! a call it admits goes to the tool unchanged.
//!
//! Main has the same list rules in
//! `services/elitea-main/internal/domain/toolkittargets`. Both sides run the
//! cases of `libs/proto/contracts/toolkit-target-cases-v1.json`.

use std::sync::Arc;

use adk_core::{AdkError, ErrorCategory, LlmRequest, ReadonlyContext, Tool, ToolContext, Toolset};
use async_trait::async_trait;
use elitea_connectors::bitbucket::client::NO_REPOSITORY_MESSAGE;
use elitea_connectors::transport::Url;
use serde_json::{Map, Value};

use super::families::bitbucket::client::normalize_target;
use super::families::qtest::project::requested_project;
use super::mcp_error::{McpErrorRedaction, family_visible_error_coded};

/// The settings key that holds the list.
pub(crate) const SETTING_KEY: &str = "allowed_targets";
/// The most entries of a list, and the most bytes of one entry.
pub(crate) const MAX_TARGETS: usize = 256;
pub(crate) const MAX_TARGET_BYTES: usize = 256;

/// The call names no target and the toolkit has no default.
pub(crate) const TARGET_REQUIRED: &str = "toolkit.target_required";
/// The target of the call is not on the toolkit's list.
pub(crate) const TARGET_NOT_ALLOWED: &str = "toolkit.target_not_allowed";

/// The entries of a list a refusal names, before "and N more".
const NAMED_ENTRIES: usize = 20;
/// The characters of a refused target a refusal repeats.
const NAMED_TARGET_CHARS: usize = 100;

/// A list that is not in the form its family reads. A toolkit with such a list
/// is not built: a list the worker cannot read must not widen to "any target".
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) struct ListError;

/// The target a call acts on, for the record of a use of a webhook grant
/// (ADR-0069 decision 14.2a). It is the target the guard of the same toolkit
/// resolves (`TargetScope::resolve`): the argument, else the default. A call
/// the guard would refuse, a tool with no target and a toolkit of a family
/// with no targets all answer `None`; the guard still refuses at the call, so
/// the answer is a record and never a permission.
pub struct CallTargets {
    scope: TargetScope,
    /// The toolkit type the settings belong to. A resolver is looked up by
    /// the name of a toolkit, and a toolkit of another type (an MCP server,
    /// a Jira toolkit) may carry the same name: it must not use this one.
    tool_type: String,
}

impl CallTargets {
    /// The resolver of one toolkit, or `None` for a type with no targets or a
    /// list the family cannot read.
    #[must_use]
    pub fn for_toolkit(tool_type: &str, settings: &Map<String, Value>) -> Option<Self> {
        TargetScope::from_settings(tool_type, settings)
            .ok()
            .flatten()
            .map(|scope| Self {
                scope,
                tool_type: tool_type.to_owned(),
            })
    }

    /// Whether this resolver belongs to a toolkit of `tool_type`.
    #[must_use]
    pub fn is_of_type(&self, tool_type: &str) -> bool {
        self.tool_type == tool_type
    }

    /// The target of one call of `tool` with `arguments`.
    #[must_use]
    pub fn of(&self, tool: &str, arguments: &Value) -> Option<String> {
        self.scope
            .resolve(tool, arguments.as_object()?)
            .ok()
            .flatten()
    }
}

/// The families that have targets, and what a target of each looks like.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum Family {
    GitHub,
    Bitbucket,
    AdoRepos,
    AdoProject,
    Qtest,
}

impl Family {
    fn of(tool_type: &str) -> Option<Self> {
        match tool_type {
            "github" => Some(Self::GitHub),
            "bitbucket" => Some(Self::Bitbucket),
            "ado_repos" => Some(Self::AdoRepos),
            "ado_boards" | "ado_plans" | "ado_wiki" => Some(Self::AdoProject),
            "qtest" => Some(Self::Qtest),
            _ => None,
        }
    }

    /// The read-only tool that lists the targets of the family a call may
    /// name (#4594). It acts on no target of its own: a toolkit with a list
    /// gets the answer cut to the list (`TargetScope::filter_listing`).
    const fn list_tool(self) -> &'static str {
        match self {
            Self::GitHub | Self::Bitbucket | Self::AdoRepos => "list_repositories",
            Self::AdoProject | Self::Qtest => "list_projects",
        }
    }

    /// What the target is called in a refusal.
    const fn noun(self) -> &'static str {
        match self {
            Self::GitHub | Self::Bitbucket | Self::AdoRepos => "repository",
            Self::AdoProject | Self::Qtest => "project",
        }
    }
}

/// The name of the tool that lists the repositories or projects of a toolkit
/// type, for the types that have targets.
#[cfg(test)]
pub(crate) fn list_tool_name(tool_type: &str) -> Option<&'static str> {
    Family::of(tool_type).map(Family::list_tool)
}

/// The refusal of a call that names no target, for a toolkit that has no
/// default and no list: the one refusal of the resolver, raised by a family
/// whose toolkit carries no resolver of its own (a toolkit with no list).
pub(crate) fn required_error(tool_type: &str) -> AdkError {
    match TargetScope::from_settings(tool_type, &Map::new()) {
        Ok(Some(scope)) => scope.required().into_error(),
        _ => family_visible_error_coded(
            ErrorCategory::InvalidInput,
            TARGET_REQUIRED,
            "No target specified: name one in the call, or configure one on the toolkit.",
            &McpErrorRedaction::default(),
        ),
    }
}

/// The list of a toolkit's settings: entries in canonical form, without
/// duplicates (case ignored), sorted. An absent key, null and an empty array
/// are the empty list, which is "no restriction".
pub(crate) fn parse_list(
    tool_type: &str,
    settings: &Map<String, Value>,
) -> Result<Vec<String>, ListError> {
    let Some(family) = Family::of(tool_type) else {
        return Ok(Vec::new());
    };
    let items = match settings.get(SETTING_KEY) {
        None | Some(Value::Null) => return Ok(Vec::new()),
        Some(Value::Array(items)) => items,
        Some(_) => return Err(ListError),
    };
    if items.len() > MAX_TARGETS {
        return Err(ListError);
    }
    let mut entries: Vec<String> = Vec::with_capacity(items.len());
    for item in items {
        let entry = entry_text(family, tool_type, item)?;
        if !entries
            .iter()
            .any(|known| known.eq_ignore_ascii_case(&entry))
        {
            entries.push(entry);
        }
    }
    entries.sort();
    Ok(entries)
}

fn entry_text(family: Family, tool_type: &str, item: &Value) -> Result<String, ListError> {
    if family == Family::Qtest {
        return project_number(item).map(|number| number.to_string());
    }
    let text = item.as_str().ok_or(ListError)?.trim();
    if text.is_empty()
        || text.len() > MAX_TARGET_BYTES
        || text
            .chars()
            .any(|character| character.is_control() || character == '\\')
    {
        return Err(ListError);
    }
    let parts: Vec<&str> = text.split('/').collect();
    let valid = match family {
        Family::GitHub | Family::Bitbucket => {
            parts.len() == 2
                && segment(tool_type, parts[0])
                && (parts[1] == "*" || segment(tool_type, parts[1]))
        }
        Family::AdoProject => parts.len() == 1 && project_name(parts[0]),
        Family::AdoRepos => parts.len() <= 2 && parts.iter().all(|part| project_name(part)),
        Family::Qtest => false,
    };
    if valid {
        Ok(text.to_owned())
    } else {
        Err(ListError)
    }
}

/// An owner, workspace, project key or repository name: letters, digits and
/// `. _ -`, and `~` for Bitbucket; a Bitbucket Cloud workspace may also be a
/// `{uuid}`. Never `.` or `..`.
fn segment(tool_type: &str, value: &str) -> bool {
    if value.is_empty() || value == "." || value == ".." || value.len() > MAX_TARGET_BYTES {
        return false;
    }
    if tool_type == "bitbucket"
        && let Some(inner) = value
            .strip_prefix('{')
            .and_then(|rest| rest.strip_suffix('}'))
    {
        return !inner.is_empty()
            && inner
                .chars()
                .all(|character| character.is_ascii_hexdigit() || character == '-');
    }
    value.bytes().all(|byte| {
        byte.is_ascii_alphanumeric()
            || matches!(byte, b'.' | b'_' | b'-')
            || (tool_type == "bitbucket" && byte == b'~')
    })
}

/// An Azure DevOps project or repository name: spaces and non-ASCII letters
/// are allowed, the wildcard is not.
fn project_name(value: &str) -> bool {
    !value.is_empty() && !value.contains('*') && value.trim() == value
}

/// A qTest project number from a JSON number or a decimal string.
fn project_number(item: &Value) -> Result<u64, ListError> {
    let number = match item {
        Value::Number(number) => number.as_u64(),
        Value::String(text) => text.trim().parse::<u64>().ok(),
        _ => None,
    };
    number.filter(|number| *number > 0).ok_or(ListError)
}

/// Whether an entry of a list covers a target. Case is ignored. An entry
/// covers itself, the targets below it (the Azure DevOps project `p` covers
/// `p/r`) and, written `owner/*`, every repository of the owner.
pub(crate) fn covers(entry: &str, target: &str) -> bool {
    let entry = entry.to_lowercase();
    let target = target.to_lowercase();
    if entry == target {
        return true;
    }
    if let Some(prefix) = entry.strip_suffix('*')
        && entry.ends_with("/*")
    {
        // The owner's repositories, not a path below one.
        return target
            .strip_prefix(prefix)
            .is_some_and(|rest| !rest.contains('/'));
    }
    target
        .strip_prefix(entry.as_str())
        .is_some_and(|rest| rest.starts_with('/'))
}

/// Whether a name holds a path separator.
fn has_separator(text: &str) -> bool {
    text.contains(['/', '\\'])
}

/// Whether a list allows a target. The empty list allows every target.
pub(crate) fn allows(list: &[String], target: &str) -> bool {
    list.is_empty() || list.iter().any(|entry| covers(entry, target))
}

/// The target a toolkit's own settings name, when they name a whole one. A
/// setting that is left out or that this cannot read gives `None`.
pub(crate) fn default_target(tool_type: &str, settings: &Map<String, Value>) -> Option<String> {
    let text = |key: &str| {
        settings
            .get(key)
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|value| !value.is_empty())
    };
    match Family::of(tool_type)? {
        Family::GitHub => github_repository(text("repository")?),
        Family::Bitbucket => Some(format!("{}/{}", text("project")?, text("repository")?)),
        Family::AdoRepos => Some(format!("{}/{}", text("project")?, text("repository_id")?)),
        Family::AdoProject => text("project").map(str::to_owned),
        Family::Qtest => project_number(settings.get("qtest_project_id")?)
            .ok()
            .map(|number| number.to_string()),
    }
}

/// `owner/name` of a GitHub toolkit's `repository` setting, which may also be
/// written as the repository's web or git URL (`GitHubToolkitConfig` reads the
/// same three forms).
pub(crate) fn github_repository(value: &str) -> Option<String> {
    let value = value.trim();
    let path = if value.starts_with("http://") || value.starts_with("https://") {
        let url = Url::parse(value).ok()?;
        if url.query().is_some() || url.fragment().is_some() {
            return None;
        }
        let segments: Vec<&str> = url
            .path_segments()?
            .filter(|segment| !segment.is_empty())
            .collect();
        if segments.len() != 2 {
            return None;
        }
        format!("{}/{}", segments[0], segments[1])
    } else if let Some(rest) = value.strip_prefix("git@") {
        rest.split_once(':')?.1.to_owned()
    } else {
        value.to_owned()
    };
    let path = path.strip_suffix(".git").unwrap_or(&path);
    let (owner, name) = path.split_once('/')?;
    (segment("github", owner) && segment("github", name)).then(|| format!("{owner}/{name}"))
}

/// The scope qualifiers GitHub reads in a search query.
const SCOPE_QUALIFIERS: [&str; 3] = ["repo:", "org:", "user:"];

fn names_search_scope(query: Option<&Value>) -> bool {
    query.and_then(Value::as_str).is_some_and(|text| {
        let lowercase = text.to_lowercase();
        SCOPE_QUALIFIERS
            .iter()
            .any(|qualifier| lowercase.contains(qualifier))
    })
}

/// The targets a search query names with `repo:`, `org:` and `user:`: an
/// `owner/name` for a repository and `owner/*` for an owner. A qualifier that
/// does not start a word (`-repo:x`, `xrepo:x`), or has no value, or a `repo:`
/// that is not `owner/name`, is an error: the search could not be bounded.
fn search_scopes(query: &str) -> Result<Vec<String>, ListError> {
    let lowercase = query.to_lowercase();
    let mut scopes = Vec::new();
    for qualifier in SCOPE_QUALIFIERS {
        for (at, _) in lowercase.match_indices(qualifier) {
            if lowercase[..at]
                .chars()
                .next_back()
                .is_some_and(|before| !before.is_whitespace())
            {
                return Err(ListError);
            }
            let rest = &lowercase[at + qualifier.len()..];
            let value = rest
                .split_whitespace()
                .next()
                .unwrap_or_default()
                .trim_matches('"');
            if value.is_empty() {
                return Err(ListError);
            }
            if qualifier == "repo:" {
                let mut parts = value.split('/');
                let (Some(owner), Some(name), None) = (parts.next(), parts.next(), parts.next())
                else {
                    return Err(ListError);
                };
                if owner.is_empty() || name.is_empty() {
                    return Err(ListError);
                }
                scopes.push(value.to_owned());
            } else {
                scopes.push(format!("{value}/*"));
            }
        }
    }
    Ok(scopes)
}

/// What a call names, before the default.
enum Extracted {
    /// The tool acts on no repository or project (a read of the account).
    Skip,
    /// The call names no target, or only a part the toolkit cannot complete.
    Unnamed,
    /// The target the call names, or that the call and the toolkit's own
    /// settings make together (a Bitbucket call that names only a repository).
    Target(String),
    /// The call sent a value that is not a target. It runs only when the
    /// toolkit has no list; the tool then refuses the value itself.
    Unreadable,
    /// The call names a project other than the toolkit's, and no repository:
    /// the toolkit's repository belongs to its own project, so there is no
    /// default to fall back on.
    Incomplete,
}

/// The one resolver of a toolkit.
pub(crate) struct TargetScope {
    family: Family,
    list: Vec<String>,
    default: Option<String>,
    /// The toolkit's own Bitbucket project and repository (empty when not
    /// set): a call may name one of them and take the other from here.
    parts: (String, String),
}

/// A call the resolver refused.
#[derive(Debug)]
pub(crate) struct Refusal {
    code: &'static str,
    category: ErrorCategory,
    message: String,
}

impl Refusal {
    #[cfg(test)]
    pub(crate) const fn code(&self) -> &'static str {
        self.code
    }

    #[cfg(test)]
    pub(crate) fn message(&self) -> &str {
        &self.message
    }

    /// The tool error the model reads: bounded, with its own stable code.
    pub(crate) fn into_error(self) -> AdkError {
        family_visible_error_coded(
            self.category,
            self.code,
            &self.message,
            &McpErrorRedaction::default(),
        )
    }
}

impl TargetScope {
    /// The resolver of a toolkit, or `None` for a type with no targets.
    pub(crate) fn from_settings(
        tool_type: &str,
        settings: &Map<String, Value>,
    ) -> Result<Option<Self>, ListError> {
        let Some(family) = Family::of(tool_type) else {
            return Ok(None);
        };
        let text = |key: &str| {
            settings
                .get(key)
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|value| !value.is_empty())
                .map(str::to_owned)
        };
        let repository_key = if family == Family::AdoRepos {
            "repository_id"
        } else {
            "repository"
        };
        let parts = (
            text("project").unwrap_or_default(),
            text(repository_key).unwrap_or_default(),
        );
        Ok(Some(Self {
            family,
            list: parse_list(tool_type, settings)?,
            default: default_target(tool_type, settings),
            parts,
        }))
    }

    /// Whether the toolkit has a list.
    pub(crate) fn is_restricted(&self) -> bool {
        !self.list.is_empty()
    }

    /// Whether the list allows a target (the empty list allows every one).
    pub(crate) fn allows_target(&self, target: &str) -> bool {
        allows(&self.list, target)
    }

    /// The refusal of a call that reaches a work item (or a tree path) of a
    /// project the list does not allow, or whose project could not be read.
    /// It is the answer of a project that is not on the list, and it names
    /// no project: the one the work item lies in is not the caller's to learn.
    pub(crate) fn work_item_refusal(&self) -> Refusal {
        let noun = self.family.noun();
        Refusal {
            code: TARGET_NOT_ALLOWED,
            category: ErrorCategory::Forbidden,
            message: format!(
                "The {noun} of this work item is not on this toolkit's allowed list, so nothing was sent. The toolkit's default {noun} is {}. Allowed targets: {}. Use one of these, or ask the toolkit owner to add it.",
                self.default_text(),
                self.list_text()
            ),
        }
    }

    /// Resolve the target of a call of `tool` with `arguments`: the argument,
    /// else the default, else [`TARGET_REQUIRED`]; refused with
    /// [`TARGET_NOT_ALLOWED`] when the list does not allow it. `Ok(None)` is a
    /// tool that acts on no target.
    pub(crate) fn resolve(
        &self,
        tool: &str,
        arguments: &Map<String, Value>,
    ) -> Result<Option<String>, Refusal> {
        let target = match self.extract(tool, arguments) {
            Extracted::Skip => {
                self.check_further_targets(tool, arguments)?;
                return Ok(None);
            }
            Extracted::Unreadable if !self.is_restricted() => return Ok(None),
            Extracted::Unreadable => return Err(self.not_allowed("the value this call names")),
            Extracted::Incomplete => return Err(self.required()),
            Extracted::Target(target) => target,
            Extracted::Unnamed => self.default.clone().ok_or_else(|| self.required())?,
        };
        if !allows(&self.list, &target) {
            return Err(self.not_allowed(&target));
        }
        self.check_further_targets(tool, arguments)?;
        Ok(Some(target))
    }

    /// The other places a GitHub call can send its work to: the repository of
    /// an issue linked to a board (`issue_repo`) and the scope qualifiers of a
    /// search. Only a toolkit with a list is asked.
    fn check_further_targets(
        &self,
        tool: &str,
        arguments: &Map<String, Value>,
    ) -> Result<(), Refusal> {
        if self.family != Family::GitHub || !self.is_restricted() {
            return Ok(());
        }
        let mut further: Vec<String> = Vec::new();
        match tool {
            "create_issue_on_project" | "update_issue_on_project" => {
                match arguments.get("issue_repo") {
                    None | Some(Value::Null) => {}
                    Some(Value::String(text)) if text.trim().is_empty() => {}
                    Some(Value::String(text)) => further.push(text.trim().to_owned()),
                    Some(_) => return Err(self.not_allowed("the value this call names")),
                }
            }
            "search_code" | "search_issues" => {
                let key = if tool == "search_code" {
                    "query"
                } else {
                    "search_query"
                };
                if let Some(Value::String(text)) = arguments.get(key) {
                    match search_scopes(text) {
                        Ok(scopes) => further.extend(scopes),
                        Err(ListError) => return Err(self.not_allowed("the search scope")),
                    }
                }
            }
            _ => {}
        }
        for target in further {
            if !allows(&self.list, &target) {
                return Err(self.not_allowed(&target));
            }
        }
        Ok(())
    }

    fn extract(&self, tool: &str, arguments: &Map<String, Value>) -> Extracted {
        if tool == self.family.list_tool() {
            return Extracted::Skip;
        }
        match self.family {
            Family::GitHub => {
                let key = match tool {
                    "get_me" => return Extracted::Skip,
                    // A code search with its own scope names its repositories
                    // in the query; `check_further_targets` judges them.
                    "search_code" if names_search_scope(arguments.get("query")) => {
                        return Extracted::Skip;
                    }
                    "list_project_issues"
                    | "search_project_issues"
                    | "create_issue_on_project"
                    | "update_issue_on_project" => "board_repo",
                    "wait_for_ci" => "repository",
                    _ => "repo_name",
                };
                match arguments.get(key) {
                    None | Some(Value::Null) => Extracted::Unnamed,
                    Some(Value::String(text)) if text.trim().is_empty() => Extracted::Unnamed,
                    Some(Value::String(text)) => Extracted::Target(text.trim().to_owned()),
                    Some(_) => Extracted::Unreadable,
                }
            }
            Family::Bitbucket => self.extract_pair(arguments, ["project", "repository"]),
            Family::AdoRepos => self.extract_pair(arguments, ["project", "repository_id"]),
            Family::AdoProject => match arguments.get("project") {
                None | Some(Value::Null) => Extracted::Unnamed,
                // A project name is one segment: `P/x` would be covered by a
                // list entry `P`, so a name with a separator is not one. The
                // placeholder `n/a` holds one too and names nothing, so the
                // placeholders go first.
                Some(Value::String(text)) => match normalize_target(Some(text.as_str())) {
                    None => Extracted::Unnamed,
                    Some(name) if has_separator(&name) => Extracted::Unreadable,
                    Some(name) => Extracted::Target(name),
                },
                Some(_) => Extracted::Unreadable,
            },
            Family::Qtest => match requested_project(arguments) {
                Ok(Some(project)) => Extracted::Target(project.to_string()),
                Ok(None) => Extracted::Unnamed,
                Err(_) => Extracted::Unreadable,
            },
        }
    }

    /// A Bitbucket or Azure DevOps Repos call names a project and a repository
    /// (`keys`), either may be left out and then comes from the toolkit
    /// (`BitbucketClient::target_key`, `Retargeting`). The repository of an
    /// Azure DevOps toolkit belongs to its own project: a call in another
    /// project names a repository of its own.
    fn extract_pair(&self, arguments: &Map<String, Value>, keys: [&str; 2]) -> Extracted {
        let mut named = [None, None];
        for (slot, key) in named.iter_mut().zip(keys) {
            match arguments.get(key) {
                None | Some(Value::Null) => {}
                Some(Value::String(text)) => {
                    let name = normalize_target(Some(text.as_str()));
                    // Neither a project nor a repository of Azure DevOps
                    // holds a separator: it would shift the target the list
                    // is read against.
                    if self.family == Family::AdoRepos && name.as_deref().is_some_and(has_separator)
                    {
                        return Extracted::Unreadable;
                    }
                    *slot = name;
                }
                Some(_) => return Extracted::Unreadable,
            }
        }
        let [project, repository] = named;
        if project.is_none() && repository.is_none() {
            return Extracted::Unnamed;
        }
        let (default_project, default_repository) = self.parts.clone();
        let own_project = project
            .as_deref()
            .is_none_or(|named| named.eq_ignore_ascii_case(&default_project));
        let project = project.unwrap_or(default_project);
        let repository = match repository {
            Some(repository) => repository,
            None if self.family == Family::AdoRepos && !own_project => {
                return Extracted::Incomplete;
            }
            None => default_repository,
        };
        if project.is_empty() || repository.is_empty() {
            // The toolkit cannot complete the target: the default is none too.
            return Extracted::Unnamed;
        }
        Extracted::Target(format!("{project}/{repository}"))
    }

    /// The answer of the family's list tool, cut to the targets the list
    /// allows. Every entry carries its `target` in the form the list is
    /// written in; an answer that does not (a list tool that changed shape)
    /// is not returned, because it could not be checked.
    pub(crate) fn filter_listing(&self, listing: Value) -> Result<Value, Refusal> {
        let unreadable = || Refusal {
            code: TARGET_NOT_ALLOWED,
            category: ErrorCategory::Forbidden,
            message: format!(
                "The targets the toolkit reaches could not be checked against its allowed list, so none were returned. Allowed targets: {}.",
                self.list_text()
            ),
        };
        let Value::Array(entries) = listing else {
            return Err(unreadable());
        };
        let mut kept = Vec::with_capacity(entries.len());
        for entry in entries {
            let target = entry
                .get("target")
                .and_then(Value::as_str)
                .ok_or_else(unreadable)?;
            if allows(&self.list, target) {
                kept.push(entry);
            }
        }
        Ok(Value::Array(kept))
    }

    fn is_list_tool(&self, tool: &str) -> bool {
        tool == self.family.list_tool()
    }

    fn list_text(&self) -> String {
        if self.list.is_empty() {
            return "any the credential reaches".to_owned();
        }
        let mut text = self
            .list
            .iter()
            .take(NAMED_ENTRIES)
            .cloned()
            .collect::<Vec<_>>()
            .join(", ");
        if self.list.len() > NAMED_ENTRIES {
            text = format!("{text}, and {} more", self.list.len() - NAMED_ENTRIES);
        }
        text
    }

    fn default_text(&self) -> &str {
        self.default.as_deref().unwrap_or("none")
    }

    fn required(&self) -> Refusal {
        let noun = self.family.noun();
        let lead = match self.family {
            Family::Bitbucket => NO_REPOSITORY_MESSAGE.to_owned(),
            Family::GitHub => {
                "No repository specified: pass repo_name as owner/name, or configure a repository on the toolkit.".to_owned()
            }
            Family::Qtest => {
                "No project specified: pass project_id, or configure a project on the toolkit."
                    .to_owned()
            }
            Family::AdoRepos => {
                "No repository specified: pass project and repository_id, or configure a project and a repository on the toolkit.".to_owned()
            }
            Family::AdoProject => {
                "No project specified: pass project, or configure a project on the toolkit."
                    .to_owned()
            }
        };
        Refusal {
            code: TARGET_REQUIRED,
            category: ErrorCategory::InvalidInput,
            message: format!(
                "{lead} The toolkit's default {noun} is {}. Allowed targets: {}.",
                self.default_text(),
                self.list_text()
            ),
        }
    }

    fn not_allowed(&self, target: &str) -> Refusal {
        let noun = self.family.noun();
        let target: String = target.chars().take(NAMED_TARGET_CHARS).collect();
        Refusal {
            code: TARGET_NOT_ALLOWED,
            category: ErrorCategory::Forbidden,
            message: format!(
                "The {noun} '{target}' is not on this toolkit's allowed list, so nothing was sent. The toolkit's default {noun} is {}. Allowed targets: {}. Use one of these, or ask the toolkit owner to add it.",
                self.default_text(),
                self.list_text()
            ),
        }
    }
}

/// Why an index run of a toolkit must not start, when the target it would read
/// is not on the toolkit's allowed list (ADR-0044 amendment 2, A2.2 rule 5).
/// `None`: the run may start (the type has no targets, the toolkit has no
/// list, or it names no target of its own, which the source refuses itself).
/// A list the worker cannot read refuses the run: it must not widen to "any
/// target". The reason names no target.
#[must_use]
pub fn index_target_refusal(
    tool_type: &str,
    settings: &Map<String, Value>,
) -> Option<&'static str> {
    let scope = match TargetScope::from_settings(tool_type, settings) {
        Ok(Some(scope)) if scope.is_restricted() => scope,
        Ok(_) => return None,
        Err(ListError) => return Some(INDEX_LIST_UNREADABLE),
    };
    let target = default_target(tool_type, settings)?;
    (!scope.allows_target(&target)).then_some(INDEX_TARGET_NOT_ALLOWED)
}

/// The reasons of [`index_target_refusal`], which an index run's failure
/// message carries. The word `target_not_allowed` is the stable part.
const INDEX_TARGET_NOT_ALLOWED: &str =
    "target_not_allowed: the repository or project of this toolkit is not on its allowed list";
const INDEX_LIST_UNREADABLE: &str =
    "target_not_allowed: the allowed list of this toolkit cannot be read";

/// The toolset of a toolkit with every tool behind its resolver. A type with
/// no targets, and a toolkit with no list, are returned as they are: there is
/// nothing to enforce, and every call runs as it ran before the list existed.
///
/// `GuardedTool` forwards every method of `adk_core` 2.3 `Tool` and `Toolset`;
/// a new method with a default body must be forwarded when that version moves.
///
/// # Errors
///
/// [`ListError`] when the list is not in the form of the family.
pub(crate) fn guard_toolset(
    tool_type: &str,
    settings: &Map<String, Value>,
    toolset: Arc<dyn Toolset>,
) -> Result<Arc<dyn Toolset>, ListError> {
    Ok(match TargetScope::from_settings(tool_type, settings)? {
        Some(scope) if scope.is_restricted() => Arc::new(GuardedToolset {
            inner: toolset,
            scope: Arc::new(scope),
        }),
        _ => toolset,
    })
}

struct GuardedToolset {
    inner: Arc<dyn Toolset>,
    scope: Arc<TargetScope>,
}

#[async_trait]
impl Toolset for GuardedToolset {
    fn name(&self) -> &str {
        self.inner.name()
    }

    async fn tools(&self, ctx: Arc<dyn ReadonlyContext>) -> adk_core::Result<Vec<Arc<dyn Tool>>> {
        Ok(self
            .inner
            .tools(ctx)
            .await?
            .into_iter()
            .map(|inner| {
                Arc::new(GuardedTool {
                    inner,
                    scope: Arc::clone(&self.scope),
                }) as Arc<dyn Tool>
            })
            .collect())
    }

    async fn process_llm_request(
        &self,
        ctx: Arc<dyn ReadonlyContext>,
        request: &mut LlmRequest,
    ) -> adk_core::Result<()> {
        self.inner.process_llm_request(ctx, request).await
    }
}

struct GuardedTool {
    inner: Arc<dyn Tool>,
    scope: Arc<TargetScope>,
}

#[async_trait]
impl Tool for GuardedTool {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn description(&self) -> &str {
        self.inner.description()
    }

    fn declaration(&self) -> Value {
        self.inner.declaration()
    }

    fn enhanced_description(&self) -> String {
        self.inner.enhanced_description()
    }

    fn is_long_running(&self) -> bool {
        self.inner.is_long_running()
    }

    fn is_builtin(&self) -> bool {
        self.inner.is_builtin()
    }

    fn parameters_schema(&self) -> Option<Value> {
        self.inner.parameters_schema()
    }

    fn response_schema(&self) -> Option<Value> {
        self.inner.response_schema()
    }

    fn required_scopes(&self) -> &[&str] {
        self.inner.required_scopes()
    }

    fn is_read_only(&self) -> bool {
        self.inner.is_read_only()
    }

    fn is_concurrency_safe(&self) -> bool {
        self.inner.is_concurrency_safe()
    }

    fn is_agent_delegation(&self) -> bool {
        self.inner.is_agent_delegation()
    }

    async fn execute(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_core::Result<Value> {
        let none = Map::new();
        let named = arguments.as_object().unwrap_or(&none);
        if let Err(refusal) = self.scope.resolve(self.inner.name(), named) {
            return Err(refusal.into_error());
        }
        if self.scope.is_list_tool(self.inner.name()) {
            let listing = self.inner.execute(context, arguments).await?;
            return self
                .scope
                .filter_listing(listing)
                .map_err(Refusal::into_error);
        }
        self.inner.execute(context, arguments).await
    }
}

#[cfg(test)]
#[path = "target_scope_tests.rs"]
mod tests;
