use std::fmt;

use serde_json::{Map, Value};
use url::Url;
use zeroize::Zeroizing;

const DEFAULT_BRANCH: &str = "main";
/// The public GitHub API, the base URL the SDK toolkit and the web form both
/// default to. A saved configuration that left the field blank means it.
const MAX_ORIGIN_BYTES: usize = 2_048;
const MAX_REPOSITORY_BYTES: usize = 512;
const MAX_BRANCH_BYTES: usize = 1_024;
const MAX_CREDENTIAL_BYTES: usize = 64 * 1_024;
const MAX_APP_PRIVATE_KEY_BYTES: usize = 128 * 1_024;
const MAX_SELECTED_TOOLS: usize = 1_024;
const MAX_TOOL_NAME_BYTES: usize = 1_024;

/// Stable authentication selector for safe control flow and diagnostics.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum GitHubAuthKind {
    Anonymous,
    Token,
    Basic,
    App,
}

/// A malformed or unsupported materialized GitHub toolkit configuration.
///
/// Configuration values can include passwords, tokens, private keys and
/// private Enterprise hosts. Debug and display intentionally expose neither a
/// field path nor a source value.
pub struct GitHubToolkitConfigError {
    message: &'static str,
    kind: GitHubConfigFault,
}

/// Which part of the materialized settings a [`GitHubToolkitConfigError`]
/// refuses. Data-free: it names a setting, never a value, so a caller can tell
/// the user what to edit.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum GitHubConfigFault {
    /// The `github_configuration` credential is missing or not an object.
    Credential,
    /// The toolkit's `repository` is blank, not `owner/name`, or not a URL of
    /// one.
    Repository,
    /// The credential's `base_url` is not a usable `https://` URL.
    BaseUrl,
    /// A plain `http://` base URL.
    PlainHttpBaseUrl,
    /// The token, username/password or GitHub App parts are incomplete or
    /// malformed.
    Authentication,
    /// Any other malformed setting (branches, selected tools).
    Other,
    /// A setting exceeds its approved size.
    Limit,
}

impl GitHubToolkitConfigError {
    #[must_use]
    pub const fn fault(&self) -> GitHubConfigFault {
        self.kind
    }
}

impl fmt::Debug for GitHubToolkitConfigError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("GitHubToolkitConfigError")
            .finish_non_exhaustive()
    }
}

impl fmt::Display for GitHubToolkitConfigError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(self.message)
    }
}

impl std::error::Error for GitHubToolkitConfigError {}

/// Claim-materialized GitHub settings for one authorized invocation.
///
/// This value is intentionally neither `Clone` nor `Debug`. Long-lived secret
/// storage uses `Zeroizing`; HTTP authorization headers are created only for a
/// concrete request. The unavoidable TLS/client copies are bounded by process
/// lifetime and are never logged or persisted by this family.
pub struct GitHubToolkitConfig {
    base_url: Url,
    repository: Box<str>,
    active_branch: Box<str>,
    base_branch: Box<str>,
    selected_tools: Vec<Box<str>>,
    always_draft_pull_requests: bool,
    auth: GitHubAuth,
}

/// The toolkit setting that makes every pull request the toolkit opens a
/// draft, whatever a tool call asks for (#3870).
pub const ALWAYS_DRAFT_PULL_REQUESTS: &str = "always_draft_pull_requests";

pub(crate) enum GitHubAuth {
    Anonymous,
    Token(Zeroizing<String>),
    Basic {
        username: Box<str>,
        password: Zeroizing<String>,
    },
    App {
        app_id: Box<str>,
        private_key: Zeroizing<String>,
    },
}

impl GitHubToolkitConfig {
    /// Parse the exact materialized settings shape produced by Main for the
    /// current SDK GitHub toolkit.
    pub fn parse(settings: &Map<String, Value>) -> Result<Self, GitHubToolkitConfigError> {
        let configuration = settings
            .get("github_configuration")
            .and_then(Value::as_object)
            .ok_or_else(|| fault(GitHubConfigFault::Credential))?;
        // No default: a GitHub Enterprise credential whose URL was cleared
        // must be refused, not silently pointed (with its token) at the
        // public API.
        let base_url = parse_base_url(
            optional_text(configuration, "base_url")?
                .ok_or_else(|| fault(GitHubConfigFault::BaseUrl))?,
        )?;
        let repository = parse_repository(
            optional_text(settings, "repository")?
                .ok_or_else(|| fault(GitHubConfigFault::Repository))?,
        )?;
        let active_branch = optional_text(settings, "active_branch")?
            .unwrap_or(DEFAULT_BRANCH)
            .to_owned()
            .into_boxed_str();
        let base_branch = optional_text(settings, "base_branch")?
            .unwrap_or(DEFAULT_BRANCH)
            .to_owned()
            .into_boxed_str();
        validate_runtime_name(&active_branch, MAX_BRANCH_BYTES)?;
        validate_runtime_name(&base_branch, MAX_BRANCH_BYTES)?;
        let selected_tools = selected_tools(settings)?;
        let always_draft_pull_requests = always_draft(settings);
        let auth = parse_auth(configuration)?;

        Ok(Self {
            base_url,
            repository,
            active_branch,
            base_branch,
            selected_tools,
            always_draft_pull_requests,
            auth,
        })
    }

    #[must_use]
    pub const fn auth_kind(&self) -> GitHubAuthKind {
        match &self.auth {
            GitHubAuth::Anonymous => GitHubAuthKind::Anonymous,
            GitHubAuth::Token(_) => GitHubAuthKind::Token,
            GitHubAuth::Basic { .. } => GitHubAuthKind::Basic,
            GitHubAuth::App { .. } => GitHubAuthKind::App,
        }
    }

    #[must_use]
    pub fn base_url(&self) -> &Url {
        &self.base_url
    }

    #[must_use]
    pub fn repository(&self) -> &str {
        &self.repository
    }

    #[must_use]
    pub fn active_branch(&self) -> &str {
        &self.active_branch
    }

    #[must_use]
    pub fn base_branch(&self) -> &str {
        &self.base_branch
    }

    #[must_use]
    pub fn selected_tools(&self) -> &[Box<str>] {
        &self.selected_tools
    }

    /// Whether every pull request this toolkit opens is a draft, whatever
    /// the call asks for. Absent, null or `false` in the saved settings is
    /// off; any other value is on (fails safe to drafts).
    #[must_use]
    pub const fn always_draft_pull_requests(&self) -> bool {
        self.always_draft_pull_requests
    }

    pub(crate) const fn auth(&self) -> &GitHubAuth {
        &self.auth
    }

    /// The user and secret a git client sends over HTTPS (basic auth):
    /// `x-access-token` and the token, or the configured user and password.
    /// `None` for a GitHub App (its git secret is an installation token
    /// minted per push: `GitHubRest::app_git_secret`) or an anonymous
    /// configuration, which pushes nothing over git. The caller sends it only
    /// to this configuration's own host.
    #[must_use]
    pub fn git_http_credential(&self) -> Option<(&str, &str)> {
        match &self.auth {
            GitHubAuth::Token(token) => Some(("x-access-token", token)),
            GitHubAuth::Basic { username, password } => Some((username, password)),
            GitHubAuth::Anonymous | GitHubAuth::App { .. } => None,
        }
    }
}

impl GitHubAuth {
    pub(crate) fn token(&self) -> Option<&str> {
        match self {
            Self::Token(value) => Some(value),
            Self::Anonymous | Self::Basic { .. } | Self::App { .. } => None,
        }
    }

    pub(crate) fn basic(&self) -> Option<(&str, &str)> {
        match self {
            Self::Basic { username, password } => Some((username, password)),
            Self::Anonymous | Self::Token(_) | Self::App { .. } => None,
        }
    }

    pub(crate) fn app(&self) -> Option<(&str, &str)> {
        match self {
            Self::App {
                app_id,
                private_key,
            } => Some((app_id, private_key)),
            Self::Anonymous | Self::Token(_) | Self::Basic { .. } => None,
        }
    }
}

fn parse_auth(configuration: &Map<String, Value>) -> Result<GitHubAuth, GitHubToolkitConfigError> {
    let token = optional_owned_secret(configuration, "access_token", MAX_CREDENTIAL_BYTES)?;
    let username = optional_text(configuration, "username")?;
    let password = optional_owned_secret(configuration, "password", MAX_CREDENTIAL_BYTES)?;
    let app_id = optional_text(configuration, "app_id")?;
    let private_key =
        optional_owned_secret(configuration, "app_private_key", MAX_APP_PRIVATE_KEY_BYTES)?;

    if username.is_some() != password.is_some() || app_id.is_some() != private_key.is_some() {
        return Err(invalid_authentication());
    }

    // Preserve the current SDK's precedence when more than one complete auth
    // section is present: token, then username/password, then GitHub App.
    if let Some(token) = token {
        validate_secret_text(&token, false)?;
        return Ok(GitHubAuth::Token(token));
    }
    if let (Some(username), Some(password)) = (username, password) {
        validate_runtime_name(username, MAX_CREDENTIAL_BYTES)?;
        validate_secret_text(&password, false)?;
        return Ok(GitHubAuth::Basic {
            username: username.to_owned().into_boxed_str(),
            password,
        });
    }
    if let (Some(app_id), Some(private_key)) = (app_id, private_key) {
        validate_runtime_name(app_id, MAX_CREDENTIAL_BYTES)?;
        validate_secret_text(&private_key, true)?;
        return Ok(GitHubAuth::App {
            app_id: app_id.to_owned().into_boxed_str(),
            private_key,
        });
    }
    Ok(GitHubAuth::Anonymous)
}

fn parse_base_url(value: &str) -> Result<Url, GitHubToolkitConfigError> {
    if value.len() > MAX_ORIGIN_BYTES {
        return Err(resource_exhausted());
    }
    let mut url = Url::parse(value).map_err(|_| fault(GitHubConfigFault::BaseUrl))?;
    if url.scheme() == "http" {
        return Err(fault(GitHubConfigFault::PlainHttpBaseUrl));
    }
    if url.scheme() != "https"
        || !url.username().is_empty()
        || url.password().is_some()
        || url.host_str().is_none()
        || url.query().is_some()
        || url.fragment().is_some()
    {
        return Err(fault(GitHubConfigFault::BaseUrl));
    }
    let path = url.path().trim_end_matches('/').to_owned();
    url.set_path(if path.is_empty() { "/" } else { &path });
    Ok(url)
}

fn parse_repository(value: &str) -> Result<Box<str>, GitHubToolkitConfigError> {
    if value.len() > MAX_REPOSITORY_BYTES {
        return Err(resource_exhausted());
    }
    if value.is_empty() || value.contains('\0') {
        return Err(fault(GitHubConfigFault::Repository));
    }
    let repository = if value.starts_with("http://") || value.starts_with("https://") {
        let url = Url::parse(value).map_err(|_| fault(GitHubConfigFault::Repository))?;
        let segments = url
            .path_segments()
            .ok_or_else(|| fault(GitHubConfigFault::Repository))?
            .filter(|segment| !segment.is_empty())
            .collect::<Vec<_>>();
        if segments.len() != 2 || url.query().is_some() || url.fragment().is_some() {
            return Err(fault(GitHubConfigFault::Repository));
        }
        format!("{}/{}", segments[0], trim_git_suffix(segments[1]))
    } else if let Some((host, path)) = value
        .strip_prefix("git@")
        .and_then(|value| value.split_once(':'))
    {
        if host.is_empty() {
            return Err(fault(GitHubConfigFault::Repository));
        }
        trim_git_suffix(path).to_owned()
    } else {
        trim_git_suffix(value).to_owned()
    };
    let mut segments = repository.split('/');
    let owner = segments.next().unwrap_or_default();
    let name = segments.next().unwrap_or_default();
    if segments.next().is_some()
        || !valid_repository_segment(owner)
        || !valid_repository_segment(name)
    {
        return Err(fault(GitHubConfigFault::Repository));
    }
    Ok(format!("{owner}/{name}").into_boxed_str())
}

fn valid_repository_segment(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 256
        && value
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'-' | b'_' | b'.'))
}

fn trim_git_suffix(value: &str) -> &str {
    value.strip_suffix(".git").unwrap_or(value)
}

fn selected_tools(
    settings: &Map<String, Value>,
) -> Result<Vec<Box<str>>, GitHubToolkitConfigError> {
    let Some(value) = settings.get("selected_tools") else {
        return Ok(Vec::new());
    };
    let tools = value.as_array().ok_or_else(invalid_configuration)?;
    if tools.len() > MAX_SELECTED_TOOLS {
        return Err(resource_exhausted());
    }
    let mut selected: Vec<Box<str>> = Vec::with_capacity(tools.len());
    for tool in tools {
        let name = tool.as_str().ok_or_else(invalid_configuration)?;
        validate_runtime_name(name, MAX_TOOL_NAME_BYTES)?;
        if !selected.iter().any(|selected| selected.as_ref() == name) {
            selected.push(name.to_owned().into_boxed_str());
        }
    }
    Ok(selected)
}

fn optional_text<'a>(
    values: &'a Map<String, Value>,
    key: &str,
) -> Result<Option<&'a str>, GitHubToolkitConfigError> {
    match values.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(value)) if value.trim().is_empty() => Ok(None),
        Some(Value::String(value)) => Ok(Some(value.as_str())),
        Some(_) => Err(invalid_configuration()),
    }
}

/// The always-draft setting. Absent, null or `false` is off; ANY other value
/// is on, so a malformed stored value fails safe to drafts. It never refuses
/// the configuration: indexing and Inventory read these settings too, and
/// elitea-main refuses a non-boolean value when the toolkit is saved.
fn always_draft(values: &Map<String, Value>) -> bool {
    !matches!(
        values.get(ALWAYS_DRAFT_PULL_REQUESTS),
        None | Some(Value::Null | Value::Bool(false))
    )
}

fn optional_owned_secret(
    values: &Map<String, Value>,
    key: &str,
    max_bytes: usize,
) -> Result<Option<Zeroizing<String>>, GitHubToolkitConfigError> {
    let Some(value) = optional_text(values, key)? else {
        return Ok(None);
    };
    if value.len() > max_bytes {
        return Err(resource_exhausted());
    }
    Ok(Some(Zeroizing::new(value.to_owned())))
}

fn validate_runtime_name(value: &str, max_bytes: usize) -> Result<(), GitHubToolkitConfigError> {
    if value.is_empty()
        || value.len() > max_bytes
        || value.chars().any(|character| character.is_ascii_control())
    {
        return Err(if value.len() > max_bytes {
            resource_exhausted()
        } else {
            invalid_configuration()
        });
    }
    Ok(())
}

fn validate_secret_text(
    value: &str,
    allow_pem_lines: bool,
) -> Result<(), GitHubToolkitConfigError> {
    if value.is_empty()
        || value.contains('\0')
        || value.chars().any(|character| {
            character.is_ascii_control()
                && !(allow_pem_lines && matches!(character, '\r' | '\n' | '\t'))
        })
    {
        return Err(invalid_authentication());
    }
    Ok(())
}

const fn fault(kind: GitHubConfigFault) -> GitHubToolkitConfigError {
    GitHubToolkitConfigError {
        message: "the materialized GitHub toolkit configuration is invalid",
        kind,
    }
}

const fn invalid_configuration() -> GitHubToolkitConfigError {
    fault(GitHubConfigFault::Other)
}

const fn invalid_authentication() -> GitHubToolkitConfigError {
    GitHubToolkitConfigError {
        message: "the materialized GitHub authentication configuration is invalid",
        kind: GitHubConfigFault::Authentication,
    }
}

const fn resource_exhausted() -> GitHubToolkitConfigError {
    GitHubToolkitConfigError {
        message: "the materialized GitHub toolkit configuration exceeds its approved limit",
        kind: GitHubConfigFault::Limit,
    }
}
