use std::collections::HashSet;
use std::fmt;

use serde_json::{Map, Value};
use url::Url;
use zeroize::Zeroizing;

const MAX_ORGANIZATION_URL_BYTES: usize = 2 * 1_024;
const MAX_TOKEN_BYTES: usize = 16 * 1_024;
const MAX_IDENTIFIER_BYTES: usize = 1_024;
const MAX_SELECTED_TOOLS: usize = 1_024;
const MAX_TOOL_NAME_BYTES: usize = 64;
const DEFAULT_LIMIT: i64 = 5;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AdoConfigErrorCode {
    InvalidConfiguration,
    ResourceExhausted,
}

/// Stable configuration failure that never carries the PAT or the organization.
pub struct AdoConfigError {
    code: AdoConfigErrorCode,
}

impl AdoConfigError {
    #[must_use]
    pub const fn code(&self) -> AdoConfigErrorCode {
        self.code
    }

    /// A family-level refusal of an otherwise parseable configuration.
    pub const fn invalid() -> Self {
        invalid_configuration()
    }
}

impl fmt::Debug for AdoConfigError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("AdoConfigError")
            .field("code", &self.code)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for AdoConfigError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self.code {
            AdoConfigErrorCode::InvalidConfiguration => {
                "the Azure DevOps toolkit configuration is invalid"
            }
            AdoConfigErrorCode::ResourceExhausted => {
                "the Azure DevOps toolkit configuration exceeds its approved limit"
            }
        })
    }
}

impl std::error::Error for AdoConfigError {}

/// The one Azure DevOps authority a toolset owns: the organization (or
/// collection) URL, its project, and the redeemed personal access token.
///
/// The SDK sends the PAT as `BasicAuthentication('', token)` from a
/// class-level client; here every materialized toolset owns exactly one
/// non-cloneable, non-debuggable connection.
pub struct AdoConnection {
    organization_url: Url,
    organization_text: Box<str>,
    project: Box<str>,
    token: Zeroizing<String>,
}

impl AdoConnection {
    /// The organization URL as the SDK prints it in result links, without a
    /// trailing slash.
    pub fn organization_text(&self) -> &str {
        &self.organization_text
    }

    pub fn organization_url(&self) -> &Url {
        &self.organization_url
    }

    /// The configured project; empty when the toolkit configures none (a call
    /// then names its own).
    pub fn project(&self) -> &str {
        &self.project
    }

    /// Whether the toolkit configures a project.
    #[must_use]
    pub fn has_project(&self) -> bool {
        !self.project.is_empty()
    }

    /// The same authority for another project of the organization. The
    /// credential is copied into a connection that is as guarded as this one:
    /// it is only ever sent to the same organization.
    #[must_use]
    pub fn with_project(&self, project: &str) -> Self {
        Self {
            organization_url: self.organization_url.clone(),
            organization_text: self.organization_text.clone(),
            project: project.into(),
            token: Zeroizing::new(self.token.as_str().to_owned()),
        }
    }

    pub(crate) fn token(&self) -> &str {
        &self.token
    }
}

/// Settings every ADO type shares (`ado/__init__.py::get_tools` and each
/// type's `get_toolkit`), plus the per-type optional fields the four types
/// read from the same settings object.
pub struct AdoToolkitConfig {
    connection: AdoConnection,
    limit: i64,
    selected_tools: Vec<Box<str>>,
    repository_id: Option<Box<str>>,
    base_branch: Option<Box<str>>,
    active_branch: Option<Box<str>>,
    default_wiki_identifier: Option<Box<str>>,
}

impl AdoToolkitConfig {
    pub fn parse(settings: &Map<String, Value>) -> Result<Self, AdoConfigError> {
        let configuration = settings
            .get("ado_configuration")
            .and_then(Value::as_object)
            .ok_or_else(invalid_configuration)?;
        let organization = required_text(
            configuration,
            "organization_url",
            MAX_ORGANIZATION_URL_BYTES,
        )?;
        let (organization_url, organization_text) = parse_organization(organization)?;
        let token = required_text(configuration, "token", MAX_TOKEN_BYTES)?;
        if token.trim().is_empty() {
            return Err(invalid_configuration());
        }
        // Optional: a toolkit without a project takes the project of each call
        // (absent, null and blank all mean "not configured").
        let project = match settings.get("project") {
            Some(Value::String(value)) if value.trim().is_empty() => Box::default(),
            _ => optional_identifier(settings, "project")?.unwrap_or_default(),
        };
        let limit = match settings.get("limit") {
            None | Some(Value::Null) => DEFAULT_LIMIT,
            Some(value) => value
                .as_i64()
                .filter(|limit| *limit > 0)
                .ok_or_else(invalid_configuration)?,
        };
        Ok(Self {
            connection: AdoConnection {
                organization_url,
                organization_text: organization_text.into(),
                project,
                token: Zeroizing::new(token.to_owned()),
            },
            limit,
            selected_tools: selected_tools(settings)?,
            repository_id: optional_identifier(settings, "repository_id")?,
            base_branch: optional_identifier(settings, "base_branch")?,
            active_branch: optional_identifier(settings, "active_branch")?,
            default_wiki_identifier: optional_identifier(settings, "default_wiki_identifier")?,
        })
    }

    pub fn connection(&self) -> &AdoConnection {
        &self.connection
    }

    #[must_use]
    pub fn selected_tools(&self) -> &[Box<str>] {
        &self.selected_tools
    }

    pub const fn limit(&self) -> i64 {
        self.limit
    }

    pub fn repository_id(&self) -> Option<&str> {
        self.repository_id.as_deref()
    }

    pub fn base_branch(&self) -> Option<&str> {
        self.base_branch.as_deref()
    }

    pub fn active_branch(&self) -> Option<&str> {
        self.active_branch.as_deref()
    }

    pub fn default_wiki_identifier(&self) -> Option<&str> {
        self.default_wiki_identifier.as_deref()
    }

    /// Split the configuration into the connection a client owns and the
    /// remaining per-family settings.
    pub fn into_parts(self) -> (AdoConnection, AdoFamilySettings) {
        (
            self.connection,
            AdoFamilySettings {
                limit: self.limit,
                repository_id: self.repository_id,
                base_branch: self.base_branch,
                active_branch: self.active_branch,
                default_wiki_identifier: self.default_wiki_identifier,
            },
        )
    }
}

/// The non-credential settings left once the connection moved into a client.
pub struct AdoFamilySettings {
    pub limit: i64,
    pub repository_id: Option<Box<str>>,
    pub base_branch: Option<Box<str>>,
    pub active_branch: Option<Box<str>>,
    pub default_wiki_identifier: Option<Box<str>>,
}

/// The SDK hands `organization_url` straight to `Connection(base_url=...)`, so
/// both `https://dev.azure.com/<org>` and an Azure DevOps Server collection
/// such as `https://ado.example.com/tfs/DefaultCollection` work. Only HTTPS
/// is admitted here: the PAT travels as Basic credentials.
fn parse_organization(value: &str) -> Result<(Url, String), AdoConfigError> {
    let trimmed = value.trim().trim_end_matches('/');
    let url = Url::parse(trimmed).map_err(|_| invalid_configuration())?;
    if url.scheme() != "https"
        || url.host_str().is_none_or(str::is_empty)
        || !url.username().is_empty()
        || url.password().is_some()
        || url.query().is_some()
        || url.fragment().is_some()
        || url.cannot_be_a_base()
    {
        return Err(invalid_configuration());
    }
    let text = url.as_str().trim_end_matches('/').to_owned();
    Ok((url, text))
}

fn required_text<'a>(
    object: &'a Map<String, Value>,
    name: &str,
    limit: usize,
) -> Result<&'a str, AdoConfigError> {
    let value = object
        .get(name)
        .and_then(Value::as_str)
        .ok_or_else(invalid_configuration)?;
    validate_text(value, limit)?;
    Ok(value)
}

fn optional_identifier(
    object: &Map<String, Value>,
    name: &str,
) -> Result<Option<Box<str>>, AdoConfigError> {
    match object.get(name) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(value)) if value.is_empty() => Ok(None),
        Some(Value::String(value)) => {
            validate_text(value, MAX_IDENTIFIER_BYTES)?;
            validate_identifier(value)?;
            Ok(Some(value.as_str().into()))
        }
        Some(_) => Err(invalid_configuration()),
    }
}

fn validate_text(value: &str, limit: usize) -> Result<(), AdoConfigError> {
    if value.len() > limit {
        return Err(resource_exhausted());
    }
    if value.is_empty() || value.bytes().any(|byte| matches!(byte, 0 | b'\r' | b'\n')) {
        return Err(invalid_configuration());
    }
    Ok(())
}

fn validate_identifier(value: &str) -> Result<(), AdoConfigError> {
    if value.trim().is_empty() || value.chars().any(char::is_control) {
        return Err(invalid_configuration());
    }
    Ok(())
}

fn selected_tools(settings: &Map<String, Value>) -> Result<Vec<Box<str>>, AdoConfigError> {
    let Some(value) = settings.get("selected_tools") else {
        return Ok(Vec::new());
    };
    if value.is_null() {
        return Ok(Vec::new());
    }
    let values = value.as_array().ok_or_else(invalid_configuration)?;
    if values.len() > MAX_SELECTED_TOOLS {
        return Err(resource_exhausted());
    }
    let mut seen = HashSet::with_capacity(values.len());
    let mut selected = Vec::with_capacity(values.len());
    for value in values {
        let value = value.as_str().ok_or_else(invalid_configuration)?;
        validate_text(value, MAX_TOOL_NAME_BYTES)?;
        if seen.insert(value) {
            selected.push(value.into());
        }
    }
    Ok(selected)
}

const fn invalid_configuration() -> AdoConfigError {
    AdoConfigError {
        code: AdoConfigErrorCode::InvalidConfiguration,
    }
}

const fn resource_exhausted() -> AdoConfigError {
    AdoConfigError {
        code: AdoConfigErrorCode::ResourceExhausted,
    }
}
